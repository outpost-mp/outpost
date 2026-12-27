package pdf

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rc4"
	"crypto/sha256"
	"crypto/sha512"
	"errors"
	"fmt"
)

// ErrPassword: the file opens only with a password. Many encrypted files open without one: they ask viewers not to print
// or copy, and are read here like any other.
var ErrPassword = errors.New("the PDF needs a password")

// How a file's strings or streams are encrypted.
const (
	plain = iota
	useRC4
	useAES128
	useAES256
)

type crypt struct {
	key              []byte
	strings, streams int
}

var passwordPad = []byte{
	0x28, 0xBF, 0x4E, 0x5E, 0x4E, 0x75, 0x8A, 0x41, 0x64, 0x00, 0x4E, 0x56, 0xFF, 0xFA, 0x01, 0x08,
	0x2E, 0x2E, 0x00, 0xB6, 0xD0, 0x68, 0x3E, 0x80, 0x2F, 0x0C, 0xA9, 0xFE, 0x64, 0x53, 0x69, 0x7A,
}

// decryption finds the key of an encrypted file for an empty password. See PDF 32000-2, 7.6.
func (r *Reader) decryption() error {
	if r.crypt != nil || r.trailer["Encrypt"] == nil {
		return nil
	}
	e := r.Trailer().Key("Encrypt")
	if e.Kind() != Dict {
		return nil // a reference to nothing: the file is most likely not encrypted
	}
	if f := e.Key("Filter").Name(); f != "Standard" {
		return fmt.Errorf("it is protected in a way that only its own program can open (%s)", f)
	}
	V, R := e.Key("V").Int64(), e.Key("R").Int64()
	c := &crypt{}
	bits := e.Key("Length").Int64()
	switch V {
	case 1:
		bits, c.strings, c.streams = 40, useRC4, useRC4
	case 2, 3:
		c.strings, c.streams = useRC4, useRC4
	case 4, 5:
		method := func(key string) int {
			switch e.Key("CF").Key(e.Key(key).Name()).Key("CFM").Name() {
			case "V2":
				return useRC4
			case "AESV2":
				return useAES128
			case "AESV3":
				return useAES256
			}
			return plain
		}
		c.strings, c.streams = method("StrF"), method("StmF")
		bits = 128 // whatever Length says
	default:
		return fmt.Errorf("it is encrypted in a way that is not known here (version %d)", V)
	}
	if bits < 40 || bits > 128 || bits%8 != 0 {
		bits = 40
	}
	O, U := []byte(e.Key("O").RawString()), []byte(e.Key("U").RawString())
	if R >= 5 {
		c.key = fileKey256(R, O, U, []byte(e.Key("OE").RawString()), []byte(e.Key("UE").RawString()))
	} else {
		if len(O) < 32 || len(U) < 16 {
			return ErrPassword
		}
		O = O[:32]
		c.key = fileKey(R, int(bits/8), nil, O, U, e.Key("P").Int64(), r.fileID(), e.Key("EncryptMetadata"))
		if c.key == nil { // an empty owner's password gives the user's
			c.key = fileKey(R, int(bits/8), userPassword(R, int(bits/8), O), O, U, e.Key("P").Int64(), r.fileID(), e.Key("EncryptMetadata"))
		}
	}
	if c.key == nil {
		return ErrPassword
	}
	r.crypt = c
	r.packed, r.packedSize = map[uint32]*objStm{}, 0
	return nil
}

func (r *Reader) fileID() []byte { return []byte(r.Trailer().Key("ID").Index(0).RawString()) }

func padded(pw []byte) []byte { return append(bytes.Clone(pw), passwordPad...)[:32] }

// rounds encrypts data with RC4 under key, and for the newer revisions 19 times more under keys made from it; back undoes it.
func rounds(R int64, key, data []byte, back bool) []byte {
	data = bytes.Clone(data)
	n := 1
	if R >= 3 {
		n = 20
	}
	for i := range n {
		if back {
			i = n - 1 - i
		}
		k := bytes.Clone(key)
		for j := range k {
			k[j] ^= byte(i)
		}
		c, _ := rc4.NewCipher(k) // 5 to 16 bytes, which is always allowed
		c.XORKeyStream(data, data)
	}
	return data
}

// fileKey is the key for a user's password of revisions 2 to 4, or nil when the password is wrong.
func fileKey(R int64, size int, pw, O, U []byte, P int64, id []byte, metadata Value) []byte {
	h := md5.New()
	h.Write(padded(pw))
	h.Write(O)
	h.Write([]byte{byte(P), byte(P >> 8), byte(P >> 16), byte(P >> 24)})
	h.Write(id)
	if on, ok := metadata.data.(bool); R >= 4 && ok && !on {
		h.Write([]byte{0xFF, 0xFF, 0xFF, 0xFF})
	}
	key := h.Sum(nil)
	if R == 2 {
		key = key[:size]
		if !bytes.HasPrefix(rounds(R, key, passwordPad, false), U[:min(len(U), 32)]) {
			return nil
		}
		return key
	}
	for range 50 {
		sum := md5.Sum(key[:size])
		key = sum[:]
	}
	key = key[:size]
	sum := md5.Sum(append(bytes.Clone(passwordPad), id...))
	if !bytes.Equal(rounds(R, key, sum[:], false), U[:16]) {
		return nil
	}
	return key
}

// userPassword is the user's password that an empty owner's password gives.
func userPassword(R int64, size int, O []byte) []byte {
	sum := md5.Sum(passwordPad)
	key := sum[:]
	if R >= 3 {
		for range 50 {
			sum = md5.Sum(key)
			key = sum[:]
		}
	}
	return rounds(R, key[:size], O, true)
}

// fileKey256 is the key of revisions 5 and 6, which the file itself holds encrypted, or nil when it has a password.
func fileKey256(R int64, O, U, OE, UE []byte) []byte {
	try := func(entry, sealed, user []byte) []byte {
		if len(entry) < 48 || len(sealed) < 32 {
			return nil
		}
		hash := func(salt []byte) []byte {
			sum := sha256.Sum256(append(bytes.Clone(salt), user...))
			if R == 5 {
				return sum[:]
			}
			return hardHash(sum[:], user)
		}
		if !bytes.Equal(hash(entry[32:40]), entry[:32]) {
			return nil
		}
		block, err := aes.NewCipher(hash(entry[40:48]))
		if err != nil {
			return nil
		}
		key := make([]byte, 32)
		cipher.NewCBCDecrypter(block, make([]byte, aes.BlockSize)).CryptBlocks(key, sealed[:32])
		return key
	}
	if key := try(U, UE, nil); key != nil {
		return key
	}
	if len(U) < 48 {
		return nil
	}
	return try(O, OE, U[:48])
}

// hardHash is algorithm 2.B for an empty password.
func hardHash(k, user []byte) []byte {
	for i := 0; ; i++ {
		block, err := aes.NewCipher(k[:16])
		if err != nil {
			return nil
		}
		e := bytes.Repeat(append(bytes.Clone(k), user...), 64)
		cipher.NewCBCEncrypter(block, k[16:32]).CryptBlocks(e, e)
		sum := 0
		for _, c := range e[:16] {
			sum += int(c)
		}
		switch sum % 3 {
		case 0:
			s := sha256.Sum256(e)
			k = s[:]
		case 1:
			s := sha512.Sum384(e)
			k = s[:]
		default:
			s := sha512.Sum512(e)
			k = s[:]
		}
		if i >= 63 && int(e[len(e)-1]) <= i-31 {
			return k[:32]
		}
	}
}

func (c *crypt) text(ptr objptr, s string) string { return string(c.open(c.strings, ptr, []byte(s))) }

func (c *crypt) stream(ptr objptr, b []byte) []byte { return c.open(c.streams, ptr, b) }

func (c *crypt) open(how int, ptr objptr, b []byte) []byte {
	key := c.key
	if how == useRC4 || how == useAES128 { // a key for each object
		h := md5.New()
		h.Write(key)
		h.Write([]byte{byte(ptr.id), byte(ptr.id >> 8), byte(ptr.id >> 16), byte(ptr.gen), byte(ptr.gen >> 8)})
		if how == useAES128 {
			h.Write([]byte("sAlT"))
		}
		key = h.Sum(nil)[:min(len(key)+5, 16)]
	}
	switch how {
	case useRC4:
		out := make([]byte, len(b))
		if s, err := rc4.NewCipher(key); err == nil {
			s.XORKeyStream(out, b)
		}
		return out
	case useAES128, useAES256:
		n := len(b) &^ (aes.BlockSize - 1) // what is left over at the end is damage
		if n < 2*aes.BlockSize {
			return nil
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil
		}
		out := make([]byte, n-aes.BlockSize)
		cipher.NewCBCDecrypter(block, b[:aes.BlockSize]).CryptBlocks(out, b[aes.BlockSize:n])
		if pad := int(out[len(out)-1]); pad >= 1 && pad <= aes.BlockSize {
			out = out[:len(out)-pad]
		}
		return out
	}
	return b
}
