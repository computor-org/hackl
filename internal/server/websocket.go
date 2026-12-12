package server

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
)

// A minimal RFC 6455 server side for the loopback web UI: text frames,
// fragmentation, ping/pong and close.

const (
	wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	// Chat messages are small; four attached images fit. More is a bug or abuse.
	maxMessage = 16 << 20
)

// Conn is one WebSocket.
type Conn struct {
	c      net.Conn
	r      *bufio.Reader
	mu     sync.Mutex
	closed bool
}

// Upgrade completes the handshake.
func Upgrade(w http.ResponseWriter, r *http.Request) (*Conn, error) {
	key := r.Header.Get("Sec-WebSocket-Key")
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || key == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return nil, errors.New("not a websocket request")
	}
	h, ok := w.(http.Hijacker)
	if !ok {
		return nil, errors.New("hijacking unsupported")
	}
	c, rw, err := h.Hijack()
	if err != nil {
		return nil, err
	}
	sum := sha1.Sum([]byte(key + wsGUID))
	rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
		base64.StdEncoding.EncodeToString(sum[:]) + "\r\n\r\n")
	if err := rw.Flush(); err != nil {
		c.Close()
		return nil, err
	}
	return &Conn{c: c, r: rw.Reader}, nil
}

func (c *Conn) write(opcode byte, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return net.ErrClosed
	}
	n := len(payload)
	header := []byte{0x80 | opcode}
	switch {
	case n < 126:
		header = append(header, byte(n))
	case n < 65536:
		header = append(header, 126, byte(n>>8), byte(n))
	default:
		header = append(header, 127)
		header = binary.BigEndian.AppendUint64(header, uint64(n))
	}
	if _, err := c.c.Write(append(header, payload...)); err != nil {
		return err
	}
	return nil
}

// Send writes a text message.
func (c *Conn) Send(text []byte) error { return c.write(0x1, text) }

// Close sends a close frame and ends the connection.
func (c *Conn) Close() {
	c.write(0x8, []byte{0x03, 0xe8})
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.c.Close()
}

// Read returns the next text message. Client frames must be masked.
func (c *Conn) Read() ([]byte, error) {
	var message []byte
	for {
		var head [2]byte
		if _, err := io.ReadFull(c.r, head[:]); err != nil {
			return nil, err
		}
		fin, opcode := head[0]&0x80 != 0, head[0]&0x0f
		if head[1]&0x80 == 0 {
			return nil, errors.New("unmasked client frame")
		}
		n := uint64(head[1] & 0x7f)
		switch n {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(c.r, b[:]); err != nil {
				return nil, err
			}
			n = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(c.r, b[:]); err != nil {
				return nil, err
			}
			n = binary.BigEndian.Uint64(b[:])
		}
		if n > maxMessage || uint64(len(message))+n > maxMessage {
			return nil, errors.New("message too large")
		}
		var mask [4]byte
		if _, err := io.ReadFull(c.r, mask[:]); err != nil {
			return nil, err
		}
		payload := make([]byte, n)
		if _, err := io.ReadFull(c.r, payload); err != nil {
			return nil, err
		}
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
		switch opcode {
		case 0x8:
			c.Close()
			return nil, io.EOF
		case 0x9:
			c.write(0xa, payload)
			continue
		case 0xa:
			continue
		case 0x0, 0x1, 0x2:
		default:
			return nil, errors.New("bad opcode")
		}
		message = append(message, payload...)
		if fin {
			return message, nil
		}
	}
}
