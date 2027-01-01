package pieces

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"math/rand/v2"
	"testing"
)

func random(n int) []byte {
	data := make([]byte, n)
	_, _ = io.ReadFull(rand.NewChaCha8([32]byte{1}), data)
	return data
}

func TestListDescribesEveryByte(t *testing.T) {
	for _, size := range []int{1, MinSize - 1, MinSize, MinSize + 1, 5*MinSize + 7} {
		data := random(size)
		list, err := New(bytes.NewReader(data), int64(size))
		if err != nil {
			t.Fatal(err)
		}
		total := 0
		for i := range list.Hashes {
			piece := bytes.Clone(data[list.Offset(i) : int(list.Offset(i))+list.Len(i)])
			total += len(piece)
			if !list.Check(i, piece) {
				t.Fatalf("size %d: piece %d was refused", size, i)
			}
			piece[len(piece)/2] ^= 1
			if list.Check(i, piece) {
				t.Fatalf("size %d: damaged piece %d was accepted", size, i)
			}
		}
		if total != size {
			t.Fatalf("pieces hold %d of %d bytes", total, size)
		}
		again, err := Decode(list.ID(), list.Encode())
		if err != nil || again.ID() != list.ID() || again.Size != list.Size {
			t.Fatalf("size %d: list did not survive the trip: %v", size, err)
		}
	}
}

func TestCheckRefusesWrongPlaces(t *testing.T) {
	data := random(3 * MinSize)
	list, _ := New(bytes.NewReader(data), int64(len(data)))
	first := data[:MinSize]
	for _, i := range []int{-1, 1, 3, 99} {
		if list.Check(i, first) {
			t.Errorf("piece 0 was accepted as piece %d", i)
		}
	}
	if list.Check(0, nil) || list.Check(0, data) {
		t.Error("a piece of the wrong length was accepted")
	}
}

func TestPieceCountStaysInLimits(t *testing.T) {
	for _, size := range []int64{1, 16 << 20, 16<<20 + 1, 1 << 30, 4 << 30, MaxFile} {
		if n := count(size, pieceSize(size)); n < 1 || n > MaxPieces {
			t.Errorf("%d bytes make %d pieces", size, n)
		}
	}
}

func TestNewRefuses(t *testing.T) {
	for name, size := range map[string]int64{"empty": 0, "too big": MaxFile + 1, "shorter than said": 10} {
		if _, err := New(bytes.NewReader(nil), size); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDecodeRefuses(t *testing.T) {
	list, _ := New(bytes.NewReader(random(MinSize*2)), MinSize*2)
	good := list.Encode()
	if _, err := Decode(Hash{}, good); err == nil {
		t.Error("a list was accepted for another file")
	}
	// Someone can also hand out an ID that really belongs to a harmful list.
	craft := func(size uint64, piece uint32, hashes int) []byte {
		out := make([]byte, header+hashes*sha256.Size)
		binary.BigEndian.PutUint64(out, size)
		binary.BigEndian.PutUint32(out[8:], piece)
		return out
	}
	for name, data := range map[string][]byte{
		"nothing":          {},
		"short":            good[:5],
		"no bytes":         craft(0, MinSize, 0),
		"huge":             craft(1<<63, MaxSize, 1),
		"zero piece":       craft(100, 0, 1),
		"odd piece":        craft(100, 17, 6),
		"too few hashes":   craft(MinSize*3, MinSize, 2),
		"too many hashes":  craft(MinSize, MinSize, 2),
		"half a hash more": append(craft(MinSize, MinSize, 1), 1, 2),
	} {
		if _, err := Decode(sha256.Sum256(data), data); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func FuzzDecode(f *testing.F) {
	list, _ := New(bytes.NewReader(random(MinSize*2)), MinSize*2)
	f.Add(list.Encode())
	f.Fuzz(func(t *testing.T, data []byte) {
		if l, err := Decode(sha256.Sum256(data), data); err == nil && !bytes.Equal(l.Encode(), data) {
			t.Error("a list changed on the way")
		}
	})
}
