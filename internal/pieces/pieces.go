// Package pieces splits a file into pieces that can be checked one by one.
//
// A file is known by its ID, which covers the size and the hash of every piece. Whoever has the ID can tell
// whether a list of hashes is the right one, and with that list whether a piece is right, no matter who sent it.
package pieces

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

const (
	MinSize   = 16 << 10
	MaxSize   = 4 << 20
	MaxPieces = 4096
	// MaxFile is the biggest file that can be shared.
	MaxFile = int64(MaxSize) * MaxPieces
	header  = 12
	// MaxList is the size of the longest encoded list.
	MaxList = header + MaxPieces*sha256.Size
)

type Hash [sha256.Size]byte

func (h Hash) String() string               { return hex.EncodeToString(h[:]) }
func (h Hash) MarshalText() ([]byte, error) { return []byte(h.String()), nil }

func (h *Hash) UnmarshalText(text []byte) error {
	parsed, err := ParseHash(string(text))
	*h = parsed
	return err
}

func ParseHash(text string) (h Hash, err error) {
	if len(text) != 2*len(h) {
		return h, errors.New("a file ID has 64 characters")
	}
	if _, err = hex.Decode(h[:], []byte(text)); err != nil {
		return h, errors.New("a file ID has only the characters 0-9 and a-f")
	}
	return h, nil
}

// List describes the content of one file.
type List struct {
	Size      int64
	PieceSize int
	Hashes    []Hash
}

// pieceSize keeps the list short for big files and gives small files enough pieces to share out.
func pieceSize(size int64) int {
	piece := MinSize
	for piece < MaxSize && size > int64(piece)*1024 {
		piece *= 2
	}
	return piece
}

// Count is the number of pieces in a file.
func count(size int64, piece int) int { return int((size + int64(piece) - 1) / int64(piece)) }

// New reads a file of the given size and hashes its pieces.
func New(r io.Reader, size int64) (*List, error) {
	if size <= 0 {
		return nil, errors.New("the file is empty")
	}
	if size > MaxFile {
		return nil, fmt.Errorf("the file is bigger than %d GB", MaxFile>>30)
	}
	list := &List{Size: size, PieceSize: pieceSize(size)}
	buffer := make([]byte, list.PieceSize)
	for i := range count(size, list.PieceSize) {
		data := buffer[:list.Len(i)]
		if _, err := io.ReadFull(r, data); err != nil {
			return nil, fmt.Errorf("the file changed while it was read: %w", err)
		}
		list.Hashes = append(list.Hashes, sha256.Sum256(data))
	}
	return list, nil
}

// Len is the length of piece i. Only the last one can be shorter.
func (l *List) Len(i int) int {
	return int(min(int64(l.PieceSize), l.Size-int64(i)*int64(l.PieceSize)))
}

func (l *List) Offset(i int) int64 { return int64(i) * int64(l.PieceSize) }

// Check tells whether data is piece i.
func (l *List) Check(i int, data []byte) bool {
	return i >= 0 && i < len(l.Hashes) && len(data) == l.Len(i) && sha256.Sum256(data) == l.Hashes[i]
}

func (l *List) Encode() []byte {
	out := make([]byte, header, header+len(l.Hashes)*sha256.Size)
	binary.BigEndian.PutUint64(out, uint64(l.Size))
	binary.BigEndian.PutUint32(out[8:], uint32(l.PieceSize))
	for _, h := range l.Hashes {
		out = append(out, h[:]...)
	}
	return out
}

func (l *List) ID() Hash { return sha256.Sum256(l.Encode()) }

// Decode reads a list that came from somebody else. It must be the one that belongs to the ID.
func Decode(id Hash, data []byte) (*List, error) {
	if len(data) < header || sha256.Sum256(data) != id {
		return nil, errors.New("this list of pieces does not belong to the file")
	}
	// The ID can come from anywhere as well, so the numbers are checked too.
	size, piece := binary.BigEndian.Uint64(data), int(binary.BigEndian.Uint32(data[8:]))
	if size == 0 || size > uint64(MaxFile) || piece != pieceSize(int64(size)) || len(data) != header+count(int64(size), piece)*sha256.Size {
		return nil, errors.New("this file ID describes an impossible file")
	}
	list := &List{Size: int64(size), PieceSize: piece}
	for rest := data[header:]; len(rest) > 0; rest = rest[sha256.Size:] {
		list.Hashes = append(list.Hashes, Hash(rest[:sha256.Size]))
	}
	return list, nil
}
