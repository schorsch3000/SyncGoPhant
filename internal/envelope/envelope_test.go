package envelope

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"testing"
)

func roundTrip(t *testing.T, payload []byte) []byte {
	t.Helper()
	secret := []byte("0123456789abcdef0123456789abcdef")
	salt := NewSalt()
	var buf bytes.Buffer
	s, err := NewSealer(&buf, secret, "k1", salt, InfoRequest)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteJSON(map[string]string{"op": "test"}); err != nil {
		t.Fatal(err)
	}
	w := s.Writer()
	if _, err := w.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	keyID, gotSalt, pre, err := ReadPreamble(&buf)
	if err != nil || keyID != "k1" || !bytes.Equal(gotSalt, salt) {
		t.Fatalf("preamble: %q %x %v", keyID, gotSalt, err)
	}
	o, err := NewOpener(&buf, secret, gotSalt, pre, InfoRequest)
	if err != nil {
		t.Fatal(err)
	}
	var hdr map[string]string
	if err := o.ReadJSON(&hdr); err != nil || hdr["op"] != "test" {
		t.Fatalf("header: %v %v", hdr, err)
	}
	got, err := io.ReadAll(o)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestRoundTrip(t *testing.T) {
	for _, n := range []int{0, 1, MaxFrame - 1, MaxFrame, MaxFrame + 1, 3*MaxFrame + 17} {
		p := make([]byte, n)
		rand.Read(p)
		if got := roundTrip(t, p); !bytes.Equal(got, p) {
			t.Fatalf("size %d: payload mismatch", n)
		}
	}
}

func TestTamperAndTruncate(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	var buf bytes.Buffer
	s, _ := NewSealer(&buf, secret, "k1", NewSalt(), InfoRequest)
	s.WriteJSON("x")
	w := s.Writer()
	w.Write([]byte("hello world"))
	w.Close()
	full := buf.Bytes()

	open := func(b []byte) error {
		r := bytes.NewReader(b)
		_, salt, pre, err := ReadPreamble(r)
		if err != nil {
			return err
		}
		o, _ := NewOpener(r, secret, salt, pre, InfoRequest)
		var v any
		if err := o.ReadJSON(&v); err != nil {
			return err
		}
		_, err = io.ReadAll(o)
		return err
	}
	if err := open(full); err != nil {
		t.Fatalf("intact: %v", err)
	}
	bad := bytes.Clone(full)
	bad[len(bad)-1] ^= 1
	if err := open(bad); !errors.Is(err, ErrAuth) {
		t.Fatalf("tampered: %v", err)
	}
	// Drop the final frame (4 + 11 + 16 bytes).
	if err := open(full[:len(full)-31]); !errors.Is(err, ErrTruncated) {
		t.Fatalf("truncated: %v", err)
	}
	// Wrong direction key.
	r := bytes.NewReader(full)
	_, salt, pre, _ := ReadPreamble(r)
	o, _ := NewOpener(r, secret, salt, pre, InfoResponse)
	var v any
	if err := o.ReadJSON(&v); !errors.Is(err, ErrAuth) {
		t.Fatalf("wrong info: %v", err)
	}
}
