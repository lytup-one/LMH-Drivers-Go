package publish

import (
	"bufio"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"
)

// A tiny fake broker: accepts one connection, answers CONNACK, and records
// the CONNECT body and every PUBLISH packet it receives.
func TestMQTTConnectAndPublish(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	connect := make(chan []byte, 1)
	pubs := make(chan []byte, 8)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		readPacket := func() (byte, []byte, error) {
			var h [1]byte
			if _, err := io.ReadFull(c, h[:]); err != nil {
				return 0, nil, err
			}
			n, mult := 0, 1
			for {
				var b [1]byte
				if _, err := io.ReadFull(c, b[:]); err != nil {
					return 0, nil, err
				}
				n += int(b[0]&0x7F) * mult
				if b[0]&0x80 == 0 {
					break
				}
				mult *= 128
			}
			body := make([]byte, n)
			_, err := io.ReadFull(c, body)
			return h[0], body, err
		}
		h, body, err := readPacket()
		if err != nil || h != 0x10 {
			return
		}
		connect <- body
		c.Write([]byte{0x20, 0x02, 0x00, 0x00})
		for {
			h, body, err := readPacket()
			if err != nil {
				return
			}
			if h&0xF0 == 0x30 {
				pubs <- append([]byte{h}, body...)
			}
		}
	}()

	addr := ln.Addr().(*net.TCPAddr)
	connected := make(chan struct{}, 1)
	m := NewMQTT(MQTTConfig{
		Host: "127.0.0.1", Port: addr.Port, ClientID: "test-client",
		Username: "u", Password: "p",
		WillTopic: "lmh/lmh-can/status", WillPayload: "offline",
		OnConnect: func(m *MQTT) { connected <- struct{}{} },
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer m.Close()

	select {
	case <-connected:
	case <-time.After(3 * time.Second):
		t.Fatal("never connected")
	}
	body := string(<-connect)
	for _, want := range []string{"MQTT", "test-client", "lmh/lmh-can/status", "offline", "u", "p"} {
		if !strings.Contains(body, want) {
			t.Errorf("CONNECT body missing %q", want)
		}
	}
	// protocol level 4, flags: clean session | will | will retain | password | username
	if body[6] != 4 || body[7] != 0x02|0x04|0x20|0x40|0x80 {
		t.Errorf("connect level/flags = %d/0x%02X", body[6], body[7])
	}

	if err := m.Publish("lmh/bms1/state", []byte(`{"a":1}`), true); err != nil {
		t.Fatal(err)
	}
	select {
	case p := <-pubs:
		if p[0] != 0x31 { // PUBLISH, retain
			t.Errorf("fixed header = 0x%02X, want 0x31", p[0])
		}
		if !strings.Contains(string(p), "lmh/bms1/state") || !strings.HasSuffix(string(p), `{"a":1}`) {
			t.Errorf("packet = %q", p)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("publish not received")
	}
}

// The client subscribes after CONNACK, calls OnConnect only after the SUBACK,
// and hands incoming PUBLISH packets to OnMessage.
func TestMQTTSubscribe(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	subs := make(chan []byte, 1)
	suback := make(chan struct{})
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		readPacket := func() (byte, []byte, error) {
			h, err := r.ReadByte()
			if err != nil {
				return 0, nil, err
			}
			n, err := decodeLen(r)
			if err != nil {
				return 0, nil, err
			}
			body := make([]byte, n)
			_, err = io.ReadFull(r, body)
			return h, body, err
		}
		if h, _, err := readPacket(); err != nil || h != 0x10 {
			return
		}
		c.Write([]byte{0x20, 0x02, 0x00, 0x00})
		h, body, err := readPacket()
		if err != nil || h != 0x82 {
			return
		}
		subs <- body
		<-suback
		c.Write([]byte{0x90, 0x03, body[0], body[1], 0x00})
		pub := appendString(nil, "lmh/abc/cmd")
		pub = append(pub, "ping"...)
		c.Write(append(append([]byte{0x30}, encodeLen(len(pub))...), pub...))
		for {
			if _, _, err := readPacket(); err != nil {
				return
			}
		}
	}()

	addr := ln.Addr().(*net.TCPAddr)
	connected := make(chan struct{}, 1)
	msgs := make(chan string, 1)
	m := NewMQTT(MQTTConfig{
		Host: "127.0.0.1", Port: addr.Port, ClientID: "sub-client",
		Subscribe: []string{"lmh/abc/cmd"},
		OnConnect: func(m *MQTT) { connected <- struct{}{} },
		OnMessage: func(topic string, payload []byte) { msgs <- topic + " " + string(payload) },
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer m.Close()

	select {
	case body := <-subs:
		want := append([]byte{0, 1}, appendString(nil, "lmh/abc/cmd")...)
		want = append(want, 0)
		if string(body) != string(want) {
			t.Errorf("SUBSCRIBE body = % X, want % X", body, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no SUBSCRIBE")
	}
	select {
	case <-connected:
		t.Fatal("OnConnect ran before the SUBACK")
	case <-time.After(100 * time.Millisecond):
	}
	close(suback)
	select {
	case <-connected:
	case <-time.After(3 * time.Second):
		t.Fatal("OnConnect not called after SUBACK")
	}
	select {
	case got := <-msgs:
		if got != "lmh/abc/cmd ping" {
			t.Errorf("message = %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("message not delivered")
	}
}

func TestLenCodec(t *testing.T) {
	for _, n := range []int{0, 1, 127, 128, 16383, 16384, 2097151} {
		br := byteReader(encodeLen(n))
		got, err := decodeLen(&br)
		if err != nil || got != n {
			t.Errorf("len %d -> %d, %v", n, got, err)
		}
	}
}

type byteReader []byte

func (b *byteReader) ReadByte() (byte, error) {
	if len(*b) == 0 {
		return 0, io.EOF
	}
	v := (*b)[0]
	*b = (*b)[1:]
	return v, nil
}

func TestJSONLinesOnlyPrintsState(t *testing.T) {
	var sb strings.Builder
	j := &JSONLines{W: &sb}
	j.Publish("listen/status", []byte("online"), true)
	j.Publish("listen/state", []byte(`{"a":1}`), true)
	if sb.String() != "{\"a\":1}\n" {
		t.Errorf("output = %q", sb.String())
	}
}
