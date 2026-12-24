/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package memory

import (
	"encoding/json"
	"fmt"
	"time"

	"go.bison9.com/agent/spawnllm"
)

// StoredMessage is a spawnllm.Message decorated with a monotonically increasing
// sequence number assigned at write time, the UTC timestamp of when it was
// stored, and the host's metadata about it. Seq, CreatedAt and Meta are
// storage-layer-only and are never part of spawnllm.Message, so a model is
// never sent them.
//
// Construct via NewStoredMessage or NewStoredMessageAt; direct struct-literal
// construction outside this package's tests will leave CreatedAt zero and corrupt
// on-disk metadata (covered_seq_*_at on context summaries, etc.).
type StoredMessage struct {
	Seq       int64     `json:"seq"`
	CreatedAt time.Time `json:"created_at"`
	// Meta is what the host recorded about the message when it stored it
	// (where it came from, say), nil when it recorded nothing. The live
	// window keeps it with the message through every rewrite that keeps the
	// message (compaction, eviction, trimming); a message the engine writes
	// in place of others (a collapsed run's anchor) has none, and the
	// archive does not keep it.
	Meta map[string]string `json:"meta,omitempty"`
	spawnllm.Message
}

// NewStoredMessage builds a StoredMessage and stamps CreatedAt with the current
// UTC wall-clock time. Use this on the write path when no prior timestamp exists.
func NewStoredMessage(seq int64, msg spawnllm.Message) StoredMessage {
	return NewStoredMessageAt(seq, msg, time.Now().UTC())
}

// NewStoredMessageAt builds a StoredMessage with an explicit CreatedAt. If the
// supplied time is zero, CreatedAt is stamped with time.Now().UTC() to preserve
// the non-zero invariant. Use this when reading a timestamp back from a durable
// source (e.g. the archive DB).
func NewStoredMessageAt(seq int64, msg spawnllm.Message, createdAt time.Time) StoredMessage {
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	} else {
		createdAt = createdAt.UTC()
	}
	return StoredMessage{
		Seq:       seq,
		CreatedAt: createdAt,
		Message:   msg,
	}
}

// encodeMeta is meta as the window's meta column holds it: a JSON object, or
// "" for none.
func encodeMeta(meta map[string]string) (string, error) {
	if len(meta) == 0 {
		return "", nil
	}
	b, err := json.Marshal(meta)
	if err != nil {
		return "", fmt.Errorf("memory: marshal message meta: %w", err)
	}
	return string(b), nil
}

// decodeMeta reads a meta column written by encodeMeta; "" is nil.
func decodeMeta(s string) (map[string]string, error) {
	if s == "" {
		return nil, nil
	}
	var meta map[string]string
	if err := json.Unmarshal([]byte(s), &meta); err != nil {
		return nil, fmt.Errorf("memory: unmarshal message meta: %w", err)
	}
	if len(meta) == 0 {
		return nil, nil
	}
	return meta, nil
}
