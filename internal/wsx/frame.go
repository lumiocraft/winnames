package wsx

import (
	"bufio"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// RFC 6455 opcodes.
const (
	opCont  = 0x0
	opText  = 0x1
	opBin   = 0x2
	opClose = 0x8
	opPing  = 0x9
	opPong  = 0xA
)

// conn is one client connection. It is used by one virtual user at a time,
// so it has no locks.
type conn struct {
	c   net.Conn
	br  *bufio.Reader
	max int64
	in  int64 // wire bytes read, including frame headers (reader goroutine only)

	wmu       sync.Mutex // serialises writes: sends and the reader's pongs
	out       int64      // wire bytes written, under wmu
	sentClose bool       // we sent a close frame; do not echo the server's

	dead atomic.Bool
	msgs chan message  // data messages in arrival order; closed when the reader ends
	done chan struct{} // closed when the reader ends
}

// message is one received data message with the moment its last byte arrived.
type message struct {
	body  []byte
	bin   bool
	at    time.Time
	bytes int64 // wire bytes it took, headers included
	err   error // set on the last item only
}

// startReader begins timestamping messages as they arrive, so a virtual user
// that is busy thinking still gets the true arrival time later.
func (c *conn) startReader() {
	c.msgs = make(chan message, 256)
	c.done = make(chan struct{})
	go func() {
		defer close(c.done)
		defer close(c.msgs)
		for {
			before := c.in
			body, bin, err := c.readMessage()
			m := message{body: body, bin: bin, at: time.Now(), bytes: c.in - before, err: err}
			if err != nil {
				c.dead.Store(true)
				c.msgs <- m
				return
			}
			c.msgs <- m
		}
	}()
}

func (c *conn) outBytes() int64 {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return c.out
}

var errClosed = errors.New("connection closed by server")

// closeError carries the close code and reason the server sent.
type closeError struct {
	code   int
	reason string
}

func (e *closeError) Error() string {
	if e.code == 0 {
		return "server closed the connection"
	}
	return fmt.Sprintf("server closed the connection (code %d %s)", e.code, e.reason)
}

// writeFrame sends one masked frame (clients must mask, RFC 6455 5.3).
func (c *conn) writeFrame(op byte, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if op == opClose {
		c.sentClose = true
	}
	hdr := make([]byte, 0, 14)
	hdr = append(hdr, 0x80|op)
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, 0x80|byte(n))
	case n <= 0xFFFF:
		hdr = append(hdr, 0x80|126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, 0x80|127)
		hdr = binary.BigEndian.AppendUint64(hdr, uint64(n))
	}
	var key [4]byte
	if _, err := rand.Read(key[:]); err != nil {
		return err
	}
	hdr = append(hdr, key[:]...)
	body := make([]byte, n)
	for i := range payload {
		body[i] = payload[i] ^ key[i%4]
	}
	buf := append(hdr, body...)
	m, err := c.c.Write(buf)
	c.out += int64(m)
	return err
}

// readFrame reads one frame. Servers must not mask; a masked frame is a
// protocol error.
func (c *conn) readFrame() (fin bool, op byte, payload []byte, err error) {
	var h [2]byte
	if _, err = io.ReadFull(c.br, h[:]); err != nil {
		return
	}
	c.in += 2
	fin = h[0]&0x80 != 0
	if h[0]&0x70 != 0 {
		err = errors.New("protocol error: reserved bits set (no extension was negotiated)")
		return
	}
	op = h[0] & 0x0F
	if h[1]&0x80 != 0 {
		err = errors.New("protocol error: server frame is masked")
		return
	}
	n := int64(h[1] & 0x7F)
	switch n {
	case 126:
		var b [2]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return
		}
		c.in += 2
		n = int64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return
		}
		c.in += 8
		u := binary.BigEndian.Uint64(b[:])
		if u > 1<<62 {
			err = errors.New("protocol error: frame length out of range")
			return
		}
		n = int64(u)
	}
	if op >= 0x8 && (n > 125 || !fin) {
		err = errors.New("protocol error: bad control frame")
		return
	}
	if n > c.max {
		err = fmt.Errorf("message of %d bytes is over the %d byte limit", n, c.max)
		return
	}
	payload = make([]byte, n)
	if _, err = io.ReadFull(c.br, payload); err != nil {
		return
	}
	c.in += n
	return
}

// readMessage returns the next data message, answering pings and handling
// close frames on the way. isBinary tells text from binary.
func (c *conn) readMessage() (msg []byte, isBinary bool, err error) {
	var buf []byte
	var first byte
	for {
		fin, op, p, e := c.readFrame()
		if e != nil {
			return nil, false, e
		}
		switch op {
		case opPing:
			if e := c.writeFrame(opPong, p); e != nil {
				return nil, false, e
			}
			continue
		case opPong:
			continue
		case opClose:
			ce := &closeError{}
			if len(p) >= 2 {
				ce.code, ce.reason = int(binary.BigEndian.Uint16(p)), string(p[2:])
			}
			c.wmu.Lock()
			echo := !c.sentClose
			c.wmu.Unlock()
			if echo {
				_ = c.writeFrame(opClose, p) // echo the close
			}
			c.dead.Store(true)
			return nil, false, ce
		case opText, opBin:
			if first != 0 {
				return nil, false, errors.New("protocol error: new message inside a fragmented one")
			}
			first, buf = op, p
		case opCont:
			if first == 0 {
				return nil, false, errors.New("protocol error: continuation without a start")
			}
			if int64(len(buf)+len(p)) > c.max {
				return nil, false, fmt.Errorf("message is over the %d byte limit", c.max)
			}
			buf = append(buf, p...)
		default:
			return nil, false, fmt.Errorf("protocol error: unknown opcode %d", op)
		}
		if fin {
			if first == opText && !utf8.Valid(buf) {
				_ = c.writeFrame(opClose, []byte{0x03, 0xEF}) // 1007 invalid payload
				return nil, false, errors.New("protocol error: text message is not valid UTF-8")
			}
			return buf, first == opBin, nil
		}
	}
}
