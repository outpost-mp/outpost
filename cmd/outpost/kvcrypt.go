package main

// The file format of a chat's saved prompt cache on a node (node_kvcache.go).
//
// A file is a header and then the cache in sealed pieces:
//
//	"OPKV1\n" | salt (32 bytes) | header length (4 bytes, big endian) | header JSON
//	then pieces: length (4 bytes) | AES-256-GCM(piece)
//
// The key that seals the pieces is derived from the chat's key (which only the
// controller keeps) and the file's random salt, so one chat key can seal many
// files without ever repeating a nonce. Every piece is bound to the header, to
// its place in the file and to whether it is the last one, so a file that was
// cut short, reordered, or given another header does not open. The header is
// readable without the key (the node needs the model name to throw away a
// cache that no longer fits); nothing from the chat is in it.

import (
	"bufio"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

const (
	kvMagic     = "OPKV1\n"
	kvKeyLen    = 32
	kvPiece     = 1 << 20 // plain bytes per sealed piece
	kvHeaderMax = 4096
)

// kvHeader is what a node may know about a cache file without its key.
type kvHeader struct {
	Model   string `json:"model"`   // the model the cache was made with
	Sig     string `json:"sig"`     // that model's file and settings (kvModelSig): a cache is only loaded into the same
	Tokens  int    `json:"tokens"`  // prompt tokens it holds
	Created int64  `json:"created"` // unix seconds
}

var errKVFormat = errors.New("not a chat cache file, or a damaged one")

func kvFileKey(key, salt []byte) (cipher.AEAD, error) {
	if len(key) != kvKeyLen {
		return nil, errors.New("chat cache key must be 32 bytes")
	}
	fk, err := hkdf.Key(sha256.New, key, salt, "outpost chat cache v1", 32)
	if err != nil {
		return nil, err
	}
	blk, err := aes.NewCipher(fk)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

// kvNonce is the piece's number, and a mark on the last piece so a file cut
// at a piece boundary fails instead of opening as a shorter cache.
func kvNonce(n uint64, last bool) []byte {
	b := make([]byte, 12)
	binary.BigEndian.PutUint64(b[4:], n)
	if last {
		b[0] = 1
	}
	return b
}

// kvSeal writes src to dst as a cache file sealed with key.
func kvSeal(dst io.Writer, src io.Reader, key []byte, h kvHeader) error {
	salt := make([]byte, 32)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	aead, err := kvFileKey(key, salt)
	if err != nil {
		return err
	}
	hj, _ := json.Marshal(h)
	if len(hj) > kvHeaderMax {
		return errors.New("chat cache header too long")
	}
	head := append([]byte(kvMagic), salt...)
	head = binary.BigEndian.AppendUint32(head, uint32(len(hj)))
	head = append(head, hj...)
	aad := sha256.Sum256(head)
	w := bufio.NewWriterSize(dst, 1<<16)
	if _, err := w.Write(head); err != nil {
		return err
	}
	br := bufio.NewReaderSize(src, kvPiece)
	buf := make([]byte, kvPiece)
	var lenb [4]byte
	for n := uint64(0); ; n++ {
		got, err := io.ReadFull(br, buf)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return err
		}
		_, peekErr := br.Peek(1)
		last := peekErr != nil
		if last && peekErr != io.EOF {
			return peekErr
		}
		sealed := aead.Seal(nil, kvNonce(n, last), buf[:got], aad[:])
		binary.BigEndian.PutUint32(lenb[:], uint32(len(sealed)))
		if _, err := w.Write(lenb[:]); err != nil {
			return err
		}
		if _, err := w.Write(sealed); err != nil {
			return err
		}
		if last {
			return w.Flush()
		}
	}
}

// kvReadHeader reads the header of a cache file and leaves r at the first
// piece. The second result is what every piece is bound to.
func kvReadHeader(r io.Reader) (kvHeader, []byte, []byte, error) {
	var h kvHeader
	fixed := make([]byte, len(kvMagic)+32+4)
	if _, err := io.ReadFull(r, fixed); err != nil || string(fixed[:len(kvMagic)]) != kvMagic {
		return h, nil, nil, errKVFormat
	}
	hl := binary.BigEndian.Uint32(fixed[len(kvMagic)+32:])
	if hl > kvHeaderMax {
		return h, nil, nil, errKVFormat
	}
	hj := make([]byte, hl)
	if _, err := io.ReadFull(r, hj); err != nil || json.Unmarshal(hj, &h) != nil {
		return h, nil, nil, errKVFormat
	}
	aad := sha256.Sum256(append(fixed, hj...))
	return h, fixed[len(kvMagic) : len(kvMagic)+32], aad[:], nil
}

// kvOpen writes the cache in src to dst. Nothing it wrote may be used when it
// returns an error: the caller deletes dst.
func kvOpen(dst io.Writer, src io.Reader, key []byte) (kvHeader, error) {
	br := bufio.NewReaderSize(src, 1<<16)
	h, salt, aad, err := kvReadHeader(br)
	if err != nil {
		return h, err
	}
	aead, err := kvFileKey(key, salt)
	if err != nil {
		return h, err
	}
	var lenb [4]byte
	buf := make([]byte, kvPiece+aead.Overhead())
	for n := uint64(0); ; n++ {
		if _, err := io.ReadFull(br, lenb[:]); err != nil {
			return h, errKVFormat // ended without a last piece
		}
		l := binary.BigEndian.Uint32(lenb[:])
		if int(l) > len(buf) || int(l) < aead.Overhead() {
			return h, errKVFormat
		}
		if _, err := io.ReadFull(br, buf[:l]); err != nil {
			return h, errKVFormat
		}
		_, peekErr := br.Peek(1)
		last := peekErr != nil
		plain, err := aead.Open(nil, kvNonce(n, last), buf[:l], aad)
		if err != nil {
			return h, fmt.Errorf("chat cache does not open with this key (wrong key, or the file was changed)")
		}
		if _, err := dst.Write(plain); err != nil {
			return h, err
		}
		if last {
			return h, nil
		}
	}
}
