/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

// Package imagegen calls image-generation APIs: OpenAI-style
// /images/generations and /images/edits (OpenAI, compatible servers) and
// OpenRouter's /images (generation only: /images/edits is not available
// there).
//
// Each call is one request. The caller supplies the base URL, API key and
// model, and owns every policy decision. Images come back as
// protocoltypes.GeneratedImage values, exactly as a chat model's generated
// images do (LLMResponse.Images): base64 decoded into Data, a URL returned
// as URL and never fetched (Size -1), nothing filtered or capped. The
// request's timeout is the context's deadline; the default HTTP client sets
// none of its own. A non-2xx response is a *common.HTTPStatusError, which
// spawnllm.ClassifyError reads as it does a chat provider's.
package imagegen

import (
	"context"
	"io"
	"log/slog"
	"net/http"

	"go.bison9.com/agent/accounting"
	"go.bison9.com/agent/spawnllm/internal/launch"
	"go.bison9.com/agent/spawnllm/protocoltypes"
)

// Generator creates images from a prompt.
type Generator interface {
	Generate(ctx context.Context, id accounting.Identity, req *GenerateRequest) (*Result, error)
}

// Editor creates images from a prompt and input images.
type Editor interface {
	Edit(ctx context.Context, id accounting.Identity, req *EditRequest) (*Result, error)
}

// GenerateRequest is one image generation. Empty optional fields are not
// sent, so the API's defaults apply.
type GenerateRequest struct {
	// Model is the model to call (required).
	Model string
	// Prompt describes the image (required).
	Prompt string
	// N is the number of images; 0 leaves it to the API (one).
	N int
	// Size is the size in the API's terms (1024x1024, auto, …).
	Size string
	// Quality is the quality in the API's terms (low, medium, high, auto, …).
	Quality string
}

// InputImage is an image sent for editing.
type InputImage struct {
	// Data is read to the end (required).
	Data io.Reader
	// Filename is the part's file name; its extension may tell the API the
	// format. Empty sends "image".
	Filename string
	// ContentType is the image's media type (image/png, …). Empty sends
	// application/octet-stream.
	ContentType string
}

// EditRequest is one image edit.
type EditRequest struct {
	// Model is the model to call (required).
	Model string
	// Prompt describes the result (required).
	Prompt string
	// Images are the input images (at least one).
	Images []InputImage
	// Mask optionally marks, by its transparent areas, where to edit.
	Mask *InputImage
	// N, Size and Quality are as for GenerateRequest.
	N       int
	Size    string
	Quality string
}

// Result is the images of one call, in the order the API returned them.
type Result struct {
	Images []protocoltypes.GeneratedImage
	// Usage is what the API reported it used; nil when it reported nothing.
	Usage *protocoltypes.TaskUsage
	// CostUSD is the cost the API reported (OpenRouter's usage.cost, xAI's
	// usage.cost_in_usd_ticks); nil when it reported none, which is not a
	// cost of $0.00.
	CostUSD *float64
}

// Option configures a client.
type Option func(*options)

type options struct {
	httpClient *http.Client
	logger     *slog.Logger
}

// WithLogger sets the logger the client writes to; its records carry the
// attribute component "imagegen". Without it, or with nil, nothing is
// logged.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) { o.logger = l }
}

// WithHTTPClient sets the HTTP client. The default is a client with no
// timeout of its own: the context's deadline bounds each call.
func WithHTTPClient(c *http.Client) Option {
	return func(o *options) {
		if c != nil {
			o.httpClient = c
		}
	}
}

func applyOptions(opts []Option) options {
	o := options{httpClient: &http.Client{}}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return o
}

// generateSpec describes an image generation launch for accounting.
func generateSpec(provider string, req *GenerateRequest) launch.Spec {
	s := launch.Spec{Kind: accounting.KindImage, Provider: provider, Transport: accounting.TransportAPI}
	if req != nil {
		s.Model = req.Model
	}
	return s
}

// editSpec describes an image edit launch for accounting.
func editSpec(provider string, req *EditRequest) launch.Spec {
	s := launch.Spec{Kind: accounting.KindImage, Provider: provider, Transport: accounting.TransportAPI}
	if req != nil {
		s.Model = req.Model
	}
	return s
}

func resultUsage(r *Result) launch.TaskResult {
	return launch.TaskResult{
		Usage:   r.Usage,
		CostUSD: r.CostUSD,
		Images:  accounting.KnownInt(int64(len(r.Images))),
	}
}
