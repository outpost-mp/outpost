package main

// The older and the locked neighbours of the Office 97-2003 files: Word 6 and 95 documents, the text encodings of that
// time, and Excel workbooks that are encrypted although nobody set a password.

import (
	"bytes"
	"crypto/md5"
	"crypto/rc4"
	"crypto/sha1"
	"encoding/binary"
	"errors"
	"strconv"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
)

// word95Text reads a document of Word 6 or 95: one stream, letters of one byte in the code page of the document's
// language, and for a file saved with "fast save" a table of the pieces in their order.
func word95Text(wd []byte) (string, error) {
	le := binary.LittleEndian
	damaged := errors.New("the Word document is damaged: open it, save it as .docx and attach that")
	if len(wd) < 0x168 {
		return "", damaged
	}
	enc := wordLanguage(le.Uint16(wd[6:]))
	var raw []byte
	from, to := int64(le.Uint32(wd[0x18:])), int64(le.Uint32(wd[0x1C:]))
	if le.Uint16(wd[0x0A:])&0x0004 == 0 {
		if from > to || to > int64(len(wd)) {
			return "", damaged
		}
		raw = wd[from:min(to, from+maxDocText*2)]
	} else {
		at, size := int64(le.Uint32(wd[0x160:])), int64(le.Uint32(wd[0x164:]))
		if at+size > int64(len(wd)) {
			return "", damaged
		}
		plc, ok := wordPieces(wd[at : at+size])
		if !ok {
			return "", damaged
		}
		n := (len(plc) - 4) / 12
		for k := 0; k < n && len(raw) < maxDocText*2; k++ {
			chars := int64(le.Uint32(plc[4*k+4:])) - int64(le.Uint32(plc[4*k:]))
			off := int64(le.Uint32(plc[4*(n+1)+8*k+2:]))
			if chars <= 0 || off+chars > int64(len(wd)) {
				continue
			}
			raw = append(raw, wd[off:off+min(chars, int64(maxDocText*2-len(raw)))]...)
		}
	}
	if le.Uint16(wd[0x14:]) == 0x100 { // written on a Mac
		enc = charmap.Macintosh
	} else if enc == encNames["cp1252"] { // Russian text in a Word that was set to English: its fonts knew better
		if e, _ := guessEncoding(raw); e != nil {
			enc = e
		}
	}
	text, _ := enc.NewDecoder().Bytes(raw)
	out := cleanWordText(string(text), false)
	if len(raw) >= maxDocText*2 || len(out) > maxDocText {
		out += docStopped
	}
	return out, nil
}

// wordLanguage is the code page that Windows used for a language (the low ten bits of its number).
func wordLanguage(lid uint16) encoding.Encoding {
	page := "cp1252"
	switch lid & 0x3FF {
	case 0x01, 0x20, 0x29:
		page = "cp1256"
	case 0x02, 0x19, 0x22, 0x23, 0x2F:
		page = "cp1251"
	case 0x05, 0x0E, 0x15, 0x18, 0x1A, 0x1B, 0x1C, 0x24:
		page = "cp1250"
	case 0x04:
		page = "cp936"
		if lid == 0x0404 || lid == 0x0C04 {
			page = "cp950"
		}
	case 0x08:
		page = "cp1253"
	case 0x0D:
		page = "cp1255"
	case 0x11:
		page = "cp932"
	case 0x12:
		page = "cp949"
	case 0x1E:
		page = "cp874"
	case 0x1F:
		page = "cp1254"
	case 0x25, 0x26, 0x27:
		page = "cp1257"
	}
	return encNames[page]
}

// biffPage is the code page an old workbook names (record 0x42).
func biffPage(n uint16) encoding.Encoding {
	if e := encNames["cp"+strconv.Itoa(int(n))]; e != nil {
		return e
	}
	return encNames["cp1252"]
}

// excelNoPassword is what Excel encrypts a workbook with when only its structure is protected. Excel opens such a file
// without asking anything, so its owner does not know that it is encrypted.
const excelNoPassword = "VelvetSweatshop"

// biffDecrypt returns the workbook stream s in the clear when excelNoPassword opens it, and otherwise nil. pass is the
// data of its FILEPASS record. The records' heads are not encrypted, but the key stream runs on under them.
func biffDecrypt(s, pass []byte) []byte {
	le := binary.LittleEndian
	if len(pass) < 6 || le.Uint16(pass) != 1 {
		return nil
	}
	pw := make([]byte, 0, 2*len(excelNoPassword))
	for i := 0; i < len(excelNoPassword); i++ {
		pw = append(pw, excelNoPassword[i], 0)
	}
	var key func(block uint32) []byte
	var check, hash []byte // the verifier and its hash, encrypted one after the other with the key of block 0
	sum := func(b []byte) []byte { h := md5.Sum(b); return h[:] }
	switch major := le.Uint16(pass[2:]); {
	case major == 1 && len(pass) >= 6+48:
		first := sum(pw)[:5]
		var mix []byte
		for i := 0; i < 16; i++ {
			mix = append(append(mix, first...), pass[6:22]...)
		}
		base := sum(mix)[:5]
		key = func(block uint32) []byte { return sum(le.AppendUint32(bytes.Clone(base), block)) }
		check, hash = pass[22:38], pass[38:54]
	case major >= 2 && major <= 4 && len(pass) >= 14:
		size := int64(le.Uint32(pass[10:]))
		if size < 32 || 14+size+4+16+16+4+20 > int64(len(pass)) {
			return nil
		}
		bits := le.Uint32(pass[14+16:])
		if bits == 0 {
			bits = 40
		}
		v := pass[14+size:]
		if bits%8 != 0 || bits < 40 || bits > 128 || le.Uint32(v) != 16 {
			return nil
		}
		sum = func(b []byte) []byte { h := sha1.Sum(b); return h[:] }
		base := sum(append(bytes.Clone(v[4:20]), pw...))
		key = func(block uint32) []byte {
			k := sum(le.AppendUint32(bytes.Clone(base), block))[:bits/8]
			if bits == 40 {
				k = append(k, make([]byte, 11)...)
			}
			return k
		}
		check, hash = v[20:36], v[40:60]
	default:
		return nil
	}
	c, err := rc4.NewCipher(key(0))
	if err != nil {
		return nil
	}
	plain := make([]byte, len(check)+len(hash))
	c.XORKeyStream(plain, append(bytes.Clone(check), hash...))
	if !bytes.Equal(sum(plain[:16]), plain[16:]) {
		return nil
	}
	out := make([]byte, len(s))
	for at := 0; at < len(s); at += 1024 {
		c, err := rc4.NewCipher(key(uint32(at / 1024)))
		if err != nil {
			return nil
		}
		end := min(at+1024, len(s))
		c.XORKeyStream(out[at:end], s[at:end])
	}
	for p := 0; p+4 <= len(s); {
		n := int(le.Uint16(s[p+2:]))
		copy(out[p:p+4], s[p:])
		end := min(p+4+n, len(s))
		switch le.Uint16(s[p:]) {
		case 0x0809, 0x002F, 0x00E1: // BOF, FILEPASS, INTERFACEHDR are never encrypted
			copy(out[p+4:end], s[p+4:end])
		case 0x0085: // nor is a sheet's place in the stream
			copy(out[p+4:min(p+8, end)], s[p+4:end])
		}
		p = end
	}
	return out
}

// cellError is how Excel shows a cell whose formula failed.
func cellError(code byte) string {
	switch code {
	case 0x00:
		return "#NULL!"
	case 0x07:
		return "#DIV/0!"
	case 0x0F:
		return "#VALUE!"
	case 0x17:
		return "#REF!"
	case 0x1D:
		return "#NAME?"
	case 0x24:
		return "#NUM!"
	case 0x2A:
		return "#N/A"
	}
	return ""
}
