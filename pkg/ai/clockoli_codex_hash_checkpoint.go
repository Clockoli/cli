package ai

import (
	"encoding"
	"hash"
)

type codexHashCheckpoint struct {
	state        []byte
	count        int64
	alignedState []byte
}

func checkpointCodexHash(h hash.Hash) codexHashCheckpoint {
	if aligned, ok := h.(*clockoliAlignedHash); ok {
		state, _ := aligned.h.(encoding.BinaryMarshaler).MarshalBinary()
		return codexHashCheckpoint{state: state, count: aligned.count, alignedState: append([]byte(nil), aligned.state...)}
	}
	state, _ := h.(encoding.BinaryMarshaler).MarshalBinary()
	return codexHashCheckpoint{state: state}
}
func restoreCodexHash(h hash.Hash, c codexHashCheckpoint) {
	if aligned, ok := h.(*clockoliAlignedHash); ok {
		_ = aligned.h.(encoding.BinaryUnmarshaler).UnmarshalBinary(c.state)
		aligned.count = c.count
		aligned.state = c.alignedState
		return
	}
	_ = h.(encoding.BinaryUnmarshaler).UnmarshalBinary(c.state)
}
