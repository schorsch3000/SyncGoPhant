// Package envelope implements the encrypted, authenticated container used for
// every request and response body between sgp and the PHP helper.
//
// Layout:
//
//	preamble: "SGP1" | u8 len(keyID) | keyID | salt[16]
//	frames:   u32 BE (bit 31 = final, rest = len(ciphertext+tag)) | ciphertext | tag[16]
//
// Keys are derived per message with HKDF-SHA256(secret, salt, info). The frame
// nonce is the frame index, the AAD binds preamble, index and final flag.
// Frame 0 always carries a JSON header and is never final; the payload stream
// follows and ends with a final frame (which may be empty).
package envelope

import (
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
	Magic        = "SGP1"
	SaltSize     = 16
	TagSize      = 16
	MaxFrame     = 1 << 20 // max plaintext bytes per frame
	InfoRequest  = "sgp req"
	InfoResponse = "sgp resp"
	finalBit     = 1 << 31
)

var (
	ErrNotEnvelope = errors.New("envelope: not an sgp envelope")
	ErrTruncated   = errors.New("envelope: stream ended before final frame")
	ErrAuth        = errors.New("envelope: authentication failed")
)

// NewSalt returns a fresh random salt.
func NewSalt() []byte {
	s := make([]byte, SaltSize)
	if _, err := rand.Read(s); err != nil {
		panic(err)
	}
	return s
}

// Preamble builds the cleartext preamble for keyID and salt.
func Preamble(keyID string, salt []byte) ([]byte, error) {
	if len(keyID) == 0 || len(keyID) > 255 {
		return nil, fmt.Errorf("envelope: invalid key id length %d", len(keyID))
	}
	if len(salt) != SaltSize {
		return nil, fmt.Errorf("envelope: invalid salt length %d", len(salt))
	}
	p := make([]byte, 0, 5+len(keyID)+SaltSize)
	p = append(p, Magic...)
	p = append(p, byte(len(keyID)))
	p = append(p, keyID...)
	p = append(p, salt...)
	return p, nil
}

// ReadPreamble reads and parses a preamble from r.
func ReadPreamble(r io.Reader) (keyID string, salt []byte, preamble []byte, err error) {
	head := make([]byte, 5)
	if _, err = io.ReadFull(r, head); err != nil {
		return "", nil, nil, ErrNotEnvelope
	}
	if string(head[:4]) != Magic {
		return "", nil, nil, ErrNotEnvelope
	}
	rest := make([]byte, int(head[4])+SaltSize)
	if _, err = io.ReadFull(r, rest); err != nil {
		return "", nil, nil, ErrNotEnvelope
	}
	keyID = string(rest[:head[4]])
	salt = rest[head[4]:]
	return keyID, salt, append(head, rest...), nil
}

func newAEAD(secret, salt []byte, info string) (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, secret, salt, info, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func nonce(idx uint64) []byte {
	n := make([]byte, 12)
	binary.BigEndian.PutUint64(n[4:], idx)
	return n
}

func aad(preamble []byte, idx uint64, final bool) []byte {
	a := make([]byte, 0, len(preamble)+9)
	a = append(a, preamble...)
	a = binary.BigEndian.AppendUint64(a, idx)
	if final {
		a = append(a, 1)
	} else {
		a = append(a, 0)
	}
	return a
}

// Sealer writes encrypted frames.
type Sealer struct {
	w        io.Writer
	aead     cipher.AEAD
	preamble []byte
	idx      uint64
	done     bool
}

// NewSealer writes the preamble to w and returns a Sealer for the frames.
func NewSealer(w io.Writer, secret []byte, keyID string, salt []byte, info string) (*Sealer, error) {
	pre, err := Preamble(keyID, salt)
	if err != nil {
		return nil, err
	}
	a, err := newAEAD(secret, salt, info)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(pre); err != nil {
		return nil, err
	}
	return &Sealer{w: w, aead: a, preamble: pre}, nil
}

// Frame encrypts and writes one frame.
func (s *Sealer) Frame(p []byte, final bool) error {
	if s.done {
		return errors.New("envelope: write after final frame")
	}
	if len(p) > MaxFrame {
		return fmt.Errorf("envelope: frame too large (%d bytes)", len(p))
	}
	out := make([]byte, 4, 4+len(p)+TagSize)
	out = s.aead.Seal(out, nonce(s.idx), p, aad(s.preamble, s.idx, final))
	l := uint32(len(out) - 4)
	if final {
		l |= finalBit
	}
	binary.BigEndian.PutUint32(out[:4], l)
	if _, err := s.w.Write(out); err != nil {
		return err
	}
	s.idx++
	s.done = final
	return nil
}

// WriteJSON writes v as a non-final JSON frame (the header frame).
func (s *Sealer) WriteJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.Frame(b, false)
}

// Writer returns a WriteCloser that splits the payload into frames. Close
// writes the final frame.
func (s *Sealer) Writer() *Writer { return &Writer{s: s} }

// Writer streams payload bytes into frames of up to MaxFrame bytes.
type Writer struct {
	s   *Sealer
	buf []byte
}

func (w *Writer) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		// Keep a full frame buffered so the last one can carry the final flag.
		if len(w.buf) == MaxFrame {
			if err := w.s.Frame(w.buf, false); err != nil {
				return 0, err
			}
			w.buf = w.buf[:0]
		}
		c := min(MaxFrame-len(w.buf), len(p))
		w.buf = append(w.buf, p[:c]...)
		p = p[c:]
	}
	return n, nil
}

// Close writes the remaining buffer as the final frame.
func (w *Writer) Close() error { return w.s.Frame(w.buf, true) }

// Opener reads and decrypts frames.
type Opener struct {
	r        io.Reader
	aead     cipher.AEAD
	preamble []byte
	idx      uint64
	done     bool
	buf      []byte
}

// NewOpener prepares decryption of frames following an already read preamble.
func NewOpener(r io.Reader, secret, salt, preamble []byte, info string) (*Opener, error) {
	a, err := newAEAD(secret, salt, info)
	if err != nil {
		return nil, err
	}
	return &Opener{r: r, aead: a, preamble: preamble}, nil
}

// Frame reads and decrypts the next frame.
func (o *Opener) Frame() ([]byte, bool, error) {
	if o.done {
		return nil, true, io.EOF
	}
	var h [4]byte
	if _, err := io.ReadFull(o.r, h[:]); err != nil {
		return nil, false, ErrTruncated
	}
	v := binary.BigEndian.Uint32(h[:])
	final := v&finalBit != 0
	l := int(v &^ finalBit)
	if l < TagSize || l > MaxFrame+TagSize {
		return nil, false, fmt.Errorf("envelope: invalid frame length %d", l)
	}
	ct := make([]byte, l)
	if _, err := io.ReadFull(o.r, ct); err != nil {
		return nil, false, ErrTruncated
	}
	p, err := o.aead.Open(ct[:0], nonce(o.idx), ct, aad(o.preamble, o.idx, final))
	if err != nil {
		return nil, false, ErrAuth
	}
	o.idx++
	o.done = final
	return p, final, nil
}

// ReadJSON reads the header frame into v. The header frame must not be final.
func (o *Opener) ReadJSON(v any) error {
	p, final, err := o.Frame()
	if err != nil {
		return err
	}
	if final {
		return errors.New("envelope: header frame must not be final")
	}
	return json.Unmarshal(p, v)
}

// Read implements io.Reader over the payload frames. It returns io.EOF after
// the final frame and ErrTruncated if the stream ends before it.
func (o *Opener) Read(p []byte) (int, error) {
	for len(o.buf) == 0 {
		if o.done {
			return 0, io.EOF
		}
		f, _, err := o.Frame()
		if err != nil {
			return 0, err
		}
		o.buf = f
	}
	n := copy(p, o.buf)
	o.buf = o.buf[n:]
	return n, nil
}
