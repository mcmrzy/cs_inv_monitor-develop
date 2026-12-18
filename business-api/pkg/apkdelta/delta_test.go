package apkdelta

import (
	"bytes"
	"context"
	"encoding/binary"
	"math/rand"
	"testing"
)

func TestBuildReconstructsShiftedPackage(t *testing.T) {
	old := make([]byte, 30*BlockSize)
	rand.New(rand.NewSource(8)).Read(old)
	next := append([]byte("new package header"), old...)
	copy(next[7*BlockSize:], []byte("changed package contents"))
	next = append(next, []byte("new signing block")...)
	patch := Build(context.Background(), old, next)
	if len(patch) == 0 || len(patch) >= len(next)/3 || !bytes.HasPrefix(patch, []byte(Magic)) {
		t.Fatalf("unexpected patch size: %d of %d bytes", len(patch), len(next))
	}
	var result []byte
	for rest := patch[len(Magic):]; ; {
		op := rest[0]
		if op == 255 {
			break
		}
		length := int(binary.BigEndian.Uint32(rest[1:5]))
		rest = rest[5:]
		if op == 0 {
			result = append(result, rest[:length]...)
			rest = rest[length:]
		} else {
			offset := int(binary.BigEndian.Uint32(rest[:4]))
			result = append(result, old[offset:offset+length]...)
			rest = rest[4:]
		}
	}
	if !bytes.Equal(result, next) {
		t.Fatal("reconstructed APK differs from the signed target")
	}
}

func TestBuildSkipsUnrelatedOrCancelledPackages(t *testing.T) {
	old := bytes.Repeat([]byte{1}, BlockSize*5)
	next := bytes.Repeat([]byte{2}, BlockSize*5)
	if Build(context.Background(), old, next) != nil {
		t.Fatal("unrelated packages must use the full APK")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if Build(ctx, old, old) != nil {
		t.Fatal("cancelled build produced a patch")
	}
}
