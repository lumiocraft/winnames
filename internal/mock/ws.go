package mock

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A small RFC 6455 server: handshake, masked client frames, fragmentation,
// ping/pong and close. No dependencies.

const (
	opCont  = 0x0
	opText  = 0x1
	opBin   = 0x2
	opClose = 0x8
	opPing  = 0x9
	opPong  = 0xA

	maxMessage = 1 << 20
	wsGUID     = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
)

type wsConn struct {
	c  net.Conn
	br *bufio.Reader
	mu sync.Mutex // serialises writes
}

func upgrade(w http.ResponseWriter, r *http.Request) (*wsConn, error) {
	if !strings.EqualFold(r.Header.Get("upgrade"), "websocket") ||
		!strings.Contains(strings.ToLower(r.Header.Get("connection")), "upgrade") {
		apiError(w, 400, "this is a WebSocket endpoint: send an Upgrade request")
		return nil, errors.New("not an upgrade")
	}
	if r.Header.Get("sec-websocket-version") != "13" {
		w.Header().Set("sec-websocket-version", "13")
		apiError(w, 426, "only WebSocket version 13 is supported")
		return nil, errors.New("bad version")
	}
	key := r.Header.Get("sec-websocket-key")
	if raw, err := base64.StdEncoding.DecodeString(key); err != nil || len(raw) != 16 {
		apiError(w, 400, "missing or invalid Sec-WebSocket-Key")
		return nil, errors.New("bad key")
	}
	h, ok := w.(http.Hijacker)
	if !ok {
		apiError(w, 500, "server cannot upgrade")
		return nil, errors.New("no hijack")
	}
	conn, rw, err := h.Hijack()
	if err != nil {
		return nil, err
	}
	sum := sha1.Sum([]byte(key + wsGUID))
	accept := base64.StdEncoding.EncodeToString(sum[:])
	_, err = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + accept + "\r\n\r\n")
	if err == nil {
		err = rw.Flush()
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &wsConn{c: conn, br: rw.Reader}, nil
}

func (c *wsConn) writeFrame(op byte, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	hdr := []byte{0x80 | op}
	switch n := len(payload); {
	case n < 126:
		hdr = append(hdr, byte(n))
	case n <= 0xFFFF:
		hdr = append(hdr, 126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, 127)
		hdr = binary.BigEndian.AppendUint64(hdr, uint64(n))
	}
	_ = c.c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.c.Write(hdr); err != nil {
		return err
	}
	_, err := c.c.Write(payload)
	return err
}

func (c *wsConn) close(code uint16, reason string) {
	p := binary.BigEndian.AppendUint16(nil, code)
	p = append(p, reason...)
	_ = c.writeFrame(opClose, p)
	_ = c.c.Close()
}

// readMessage returns the next complete text or binary message, answering
// pings and reporting a close as io.EOF.
func (c *wsConn) readMessage() (byte, []byte, error) {
	var msg []byte
	var msgOp byte
	for {
		var h [2]byte
		if _, err := io.ReadFull(c.br, h[:]); err != nil {
			return 0, nil, err
		}
		fin, op := h[0]&0x80 != 0, h[0]&0x0F
		if h[0]&0x70 != 0 {
			c.close(1002, "reserved bits set")
			return 0, nil, errors.New("reserved bits")
		}
		if h[1]&0x80 == 0 {
			c.close(1002, "client frames must be masked")
			return 0, nil, errors.New("unmasked frame")
		}
		n := uint64(h[1] & 0x7F)
		switch n {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(c.br, b[:]); err != nil {
				return 0, nil, err
			}
			n = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(c.br, b[:]); err != nil {
				return 0, nil, err
			}
			n = binary.BigEndian.Uint64(b[:])
		}
		if n > maxMessage || uint64(len(msg))+n > maxMessage {
			c.close(1009, "message too big")
			return 0, nil, errors.New("too big")
		}
		var mask [4]byte
		if _, err := io.ReadFull(c.br, mask[:]); err != nil {
			return 0, nil, err
		}
		payload := make([]byte, n)
		if _, err := io.ReadFull(c.br, payload); err != nil {
			return 0, nil, err
		}
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
		switch op {
		case opPing:
			_ = c.writeFrame(opPong, payload)
			continue
		case opPong:
			continue
		case opClose:
			_ = c.writeFrame(opClose, payload)
			_ = c.c.Close()
			return 0, nil, io.EOF
		case opText, opBin:
			if msgOp != 0 {
				c.close(1002, "new message inside a fragmented one")
				return 0, nil, errors.New("bad fragment")
			}
			msgOp, msg = op, payload
		case opCont:
			if msgOp == 0 {
				c.close(1002, "continuation without a start")
				return 0, nil, errors.New("bad continuation")
			}
			msg = append(msg, payload...)
		default:
			c.close(1002, "unknown opcode")
			return 0, nil, errors.New("bad opcode")
		}
		if fin {
			return msgOp, msg, nil
		}
	}
}

func newWS(o SuiteOptions) *http.ServeMux {
	mux := http.NewServeMux()

	// /ws  echoes every message back with the same type
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrade(w, r)
		if err != nil {
			return
		}
		defer c.c.Close()
		for {
			op, msg, err := c.readMessage()
			if err != nil {
				return
			}
			if err := c.writeFrame(op, msg); err != nil {
				return
			}
		}
	})

	// /ws/ticker?ms=100  pushes {"seq":n,"ts":...} until the client leaves; the client may send "stop"
	mux.HandleFunc("/ws/ticker", func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrade(w, r)
		if err != nil {
			return
		}
		defer c.c.Close()
		gap := msParam(r, "ms", 100*time.Millisecond, 10*time.Second)
		if gap < time.Millisecond {
			gap = time.Millisecond
		}
		stop := make(chan struct{})
		go func() {
			defer close(stop)
			for {
				_, msg, err := c.readMessage()
				if err != nil || string(msg) == "stop" {
					return
				}
			}
		}()
		t := time.NewTicker(gap)
		defer t.Stop()
		for seq := 1; ; seq++ {
			select {
			case <-stop:
				c.close(1000, "bye")
				return
			case <-t.C:
				b, _ := json.Marshal(map[string]any{"seq": seq, "ts": time.Now().UnixMilli()})
				if c.writeFrame(opText, b) != nil {
					return
				}
			}
		}
	})

	// /ws/slowclose?ms=500  answers the first message, then closes after a delay
	mux.HandleFunc("/ws/slowclose", func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrade(w, r)
		if err != nil {
			return
		}
		defer c.c.Close()
		op, msg, err := c.readMessage()
		if err != nil {
			return
		}
		_ = c.writeFrame(op, msg)
		time.Sleep(msParam(r, "ms", 500*time.Millisecond, o.MaxDelay))
		c.close(1000, "closing after "+strconv.Itoa(int(msParam(r, "ms", 500*time.Millisecond, o.MaxDelay).Milliseconds()))+" ms")
	})
	return mux
}
