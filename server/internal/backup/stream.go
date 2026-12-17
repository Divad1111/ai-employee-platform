package backup

import (
	"bufio"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"io"
)

// V2 derives an independent key per archive. Counter nonces authenticate
// block order. An authenticated empty block is mandatory at EOF.
const streamMagic = "AIEBKP02"
const chunkSize = 1 << 20

type archiveCipher struct {
	header [44]byte // magic, key version, 32-byte salt
	cipher.AEAD
	index uint64
	buf   []byte
}

func (c *archiveCipher) init(key []byte) error {
	k, err := hkdf.Key(sha256.New, key, c.header[12:], streamMagic, 32)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		return err
	}
	c.AEAD, err = cipher.NewGCM(block)
	if err != nil {
		return err
	}
	c.buf = make([]byte, chunkSize+c.Overhead())
	return nil
}

func (c *archiveCipher) nonce() []byte {
	var n [12]byte
	binary.BigEndian.PutUint64(n[4:], c.index)
	c.index++
	return n[:]
}

type chunkWriter struct {
	archiveCipher
	w io.Writer
}

func (w *chunkWriter) writeChunk(p []byte) error {
	sealed := w.Seal(w.buf[:0], w.nonce(), p, w.header[:])
	if err := binary.Write(w.w, binary.BigEndian, uint32(len(p))); err != nil {
		return err
	}
	_, err := w.w.Write(sealed)
	return err
}

func (w *chunkWriter) Write(p []byte) (int, error) {
	n := 0
	for len(p) > 0 {
		b := p[:min(len(p), chunkSize)]
		if err := w.writeChunk(b); err != nil {
			return n, err
		}
		n += len(b)
		p = p[len(b):]
	}
	return n, nil
}

func (c *CryptoManager) encryptStream(dst io.Writer, version int) (io.Writer, func() error, error) {
	if c.initErr != nil {
		return nil, nil, c.initErr
	}
	w := &chunkWriter{w: dst}
	copy(w.header[:], streamMagic)
	binary.BigEndian.PutUint32(w.header[8:], uint32(version))
	if _, err := rand.Read(w.header[12:]); err != nil {
		return nil, nil, err
	}
	if err := w.init(c.masterKey); err != nil {
		return nil, nil, err
	}
	if _, err := dst.Write(w.header[:]); err != nil {
		return nil, nil, err
	}
	b := bufio.NewWriterSize(w, chunkSize)
	return b, func() error {
		if err := b.Flush(); err != nil {
			return err
		}
		return w.writeChunk(nil)
	}, nil
}

type chunkReader struct {
	archiveCipher
	src   io.Reader
	plain []byte
	done  bool
}

func (c *CryptoManager) decryptStream(src io.Reader) (io.Reader, error) {
	if c.initErr != nil {
		return nil, c.initErr
	}
	r := &chunkReader{src: src}
	if _, err := io.ReadFull(src, r.header[:]); err != nil {
		return nil, err
	}
	if string(r.header[:8]) != streamMagic {
		return nil, ErrInvalidCiphertext
	}
	if err := r.init(c.masterKey); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	if len(r.plain) == 0 {
		var size uint32
		if err := binary.Read(r.src, binary.BigEndian, &size); err != nil || size > chunkSize {
			return 0, ErrInvalidCiphertext
		}
		sealed := r.buf[:int(size)+r.Overhead()]
		if _, err := io.ReadFull(r.src, sealed); err != nil {
			return 0, ErrInvalidCiphertext
		}
		plain, err := r.Open(sealed[:0], r.nonce(), sealed, r.header[:])
		if err != nil {
			return 0, ErrDecryptionFailed
		}
		if size == 0 {
			if _, err := io.ReadFull(r.src, r.buf[:1]); err != io.EOF {
				return 0, ErrInvalidCiphertext
			}
			r.done = true
			return 0, io.EOF
		}
		r.plain = plain
	}
	n := copy(p, r.plain)
	r.plain = r.plain[n:]
	return n, nil
}
