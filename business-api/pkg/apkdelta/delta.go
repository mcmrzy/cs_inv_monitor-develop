// Package apkdelta builds byte-exact patches for signed Android packages.
package apkdelta

import (
	"bytes"
	"context"
	"encoding/binary"
)

const (
	Magic          = "CSAD1\n"
	BlockSize      = 4096
	MaxPackageSize = 64 << 20
	base           = uint64(257)
)

// Build returns nil when the patch would save less than 20% of the transfer.
// Old blocks are indexed by a rolling fingerprint and always compared byte for byte.
func Build(ctx context.Context, old, next []byte) []byte {
	if len(old) < BlockSize || len(next) < BlockSize || len(old) > MaxPackageSize || len(next) > MaxPackageSize || ctx.Err() != nil {
		return nil
	}
	index := make(map[uint64]int, len(old)/BlockSize)
	for offset := 0; offset+BlockSize <= len(old); offset += BlockSize {
		key := fingerprint(old[offset : offset+BlockSize])
		if _, exists := index[key]; !exists {
			index[key] = offset
		}
	}
	var power uint64 = 1
	for i := 1; i < BlockSize; i++ {
		power *= base
	}
	patch := append([]byte(nil), Magic...)
	limit := len(next) * 4 / 5
	literal, position := 0, 0
	hash := fingerprint(next[:BlockSize])
	for position+BlockSize <= len(next) {
		if position-literal+len(patch) >= limit || (position&4095 == 0 && ctx.Err() != nil) {
			return nil
		}
		offset, found := index[hash]
		if found && bytes.Equal(old[offset:offset+BlockSize], next[position:position+BlockSize]) {
			length := BlockSize
			for offset+length < len(old) && position+length < len(next) && old[offset+length] == next[position+length] {
				length++
			}
			patch = appendLiteral(patch, next[literal:position])
			patch = binary.BigEndian.AppendUint32(append(patch, 1), uint32(length))
			patch = binary.BigEndian.AppendUint32(patch, uint32(offset))
			position += length
			literal = position
			if position+BlockSize <= len(next) {
				hash = fingerprint(next[position : position+BlockSize])
			}
			continue
		}
		if position+BlockSize < len(next) {
			hash = (hash-(uint64(next[position])+1)*power)*base + uint64(next[position+BlockSize]) + 1
		}
		position++
	}
	if len(patch)+len(next)-literal+6 >= limit || ctx.Err() != nil {
		return nil
	}
	return append(appendLiteral(patch, next[literal:]), 255)
}

func appendLiteral(dst, literal []byte) []byte {
	if len(literal) == 0 {
		return dst
	}
	dst = binary.BigEndian.AppendUint32(append(dst, 0), uint32(len(literal)))
	return append(dst, literal...)
}

func fingerprint(data []byte) uint64 {
	var hash uint64
	for _, value := range data {
		hash = hash*base + uint64(value) + 1
	}
	return hash
}
