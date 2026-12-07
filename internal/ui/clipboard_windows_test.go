//go:build windows

package ui

import (
	"bytes"
	"encoding/binary"
	"image/color"
	"image/png"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/stencil-hq/tern-sdk/go/tern"
)

func TestEncodeDIBToPNG32BitAnd24Bit(t *testing.T) {
	// 1. 2x2 32-bit bottom-up BI_RGB DIB with all-zero alpha (classic Win32 GDI bitmap).
	dib32 := make([]byte, 40+2*2*4)
	binary.LittleEndian.PutUint32(dib32[0:4], 40)
	binary.LittleEndian.PutUint32(dib32[4:8], 2)
	binary.LittleEndian.PutUint32(dib32[8:12], 2) // positive = bottom-up
	binary.LittleEndian.PutUint16(dib32[12:14], 1)
	binary.LittleEndian.PutUint16(dib32[14:16], 32)
	binary.LittleEndian.PutUint32(dib32[16:20], biRGB)

	// Stored in DIB as BGRA:
	// src row 0 (bottom, y=1): (0,0) blue=(255,0,0,0), (1,0) green=(0,255,0,0)
	copy(dib32[40:48], []byte{255, 0, 0, 0, 0, 255, 0, 0})
	// src row 1 (top, y=0): (0,0) red=(0,0,255,0), (1,0) white=(255,255,255,0)
	copy(dib32[48:56], []byte{0, 0, 255, 0, 255, 255, 255, 0})

	pngBytes, err := encodeDIBToPNG(dib32)
	if err != nil {
		t.Fatalf("encodeDIBToPNG(32-bit): %v", err)
	}
	decoded, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatalf("png.Decode: %v", err)
	}
	if got := color.NRGBAModel.Convert(decoded.At(0, 0)).(color.NRGBA); got != (color.NRGBA{R: 255, G: 0, B: 0, A: 255}) {
		t.Fatalf("top-left pixel = %+v, want opaque red", got)
	}
	if got := color.NRGBAModel.Convert(decoded.At(0, 1)).(color.NRGBA); got != (color.NRGBA{R: 0, G: 0, B: 255, A: 255}) {
		t.Fatalf("bottom-left pixel = %+v, want opaque blue", got)
	}

	// 2. 1x1 24-bit top-down BI_RGB DIB (4-byte padded stride).
	dib24 := make([]byte, 40+4)
	binary.LittleEndian.PutUint32(dib24[0:4], 40)
	binary.LittleEndian.PutUint32(dib24[4:8], 1)
	minusOne := int32(-1)
	binary.LittleEndian.PutUint32(dib24[8:12], uint32(minusOne))
	binary.LittleEndian.PutUint16(dib24[12:14], 1)
	binary.LittleEndian.PutUint16(dib24[14:16], 24)
	copy(dib24[40:43], []byte{0x30, 0x20, 0x10}) // B=0x30, G=0x20, R=0x10

	png24, err := encodeDIBToPNG(dib24)
	if err != nil {
		t.Fatalf("encodeDIBToPNG(24-bit): %v", err)
	}
	dec24, err := png.Decode(bytes.NewReader(png24))
	if err != nil {
		t.Fatalf("png.Decode(24-bit): %v", err)
	}
	if got := color.NRGBAModel.Convert(dec24.At(0, 0)).(color.NRGBA); got != (color.NRGBA{R: 0x10, G: 0x20, B: 0x30, A: 0xFF}) {
		t.Fatalf("24-bit pixel = %+v, want {R:16 G:32 B:48 A:255}", got)
	}
}

func TestEncodeDIBV5BitfieldsAndCorruptHeaders(t *testing.T) {
	// 1. 124-byte BITMAPV5HEADER with BI_BITFIELDS + duplicate 12-byte GDI mask table
	// and real translucent alpha channel (A=0x80).
	const v5HeaderSize = 124
	dibV5 := make([]byte, v5HeaderSize+12+4)
	binary.LittleEndian.PutUint32(dibV5[0:4], v5HeaderSize)
	binary.LittleEndian.PutUint32(dibV5[4:8], 1)
	binary.LittleEndian.PutUint32(dibV5[8:12], 1)
	binary.LittleEndian.PutUint16(dibV5[12:14], 1)
	binary.LittleEndian.PutUint16(dibV5[14:16], 32)
	binary.LittleEndian.PutUint32(dibV5[16:20], biBitfields)
	binary.LittleEndian.PutUint32(dibV5[40:44], 0x00FF0000) // R
	binary.LittleEndian.PutUint32(dibV5[44:48], 0x0000FF00) // G
	binary.LittleEndian.PutUint32(dibV5[48:52], 0x000000FF) // B
	binary.LittleEndian.PutUint32(dibV5[52:56], 0xFF000000) // A
	// Synthesized duplicate 12-byte RGB masks after V5 header:
	binary.LittleEndian.PutUint32(dibV5[124:128], 0x00FF0000)
	binary.LittleEndian.PutUint32(dibV5[128:132], 0x0000FF00)
	binary.LittleEndian.PutUint32(dibV5[132:136], 0x000000FF)
	// Pixel ARGB = 0x80112233 -> R=0x11, G=0x22, B=0x33, A=0x80
	binary.LittleEndian.PutUint32(dibV5[136:140], 0x80112233)

	pngV5, err := encodeDIBToPNG(dibV5)
	if err != nil {
		t.Fatalf("encodeDIBToPNG(DIBv5): %v", err)
	}
	decV5, err := png.Decode(bytes.NewReader(pngV5))
	if err != nil {
		t.Fatalf("png.Decode(DIBv5): %v", err)
	}
	if got := color.NRGBAModel.Convert(decV5.At(0, 0)).(color.NRGBA); got != (color.NRGBA{R: 0x11, G: 0x22, B: 0x33, A: 0x80}) {
		t.Fatalf("DIBv5 pixel = %+v, want {R:17 G:34 B:51 A:128}", got)
	}

	// 2. Malformed / overflow headers must return clean errors without panicking.
	badSize := make([]byte, 48)
	binary.LittleEndian.PutUint32(badSize[0:4], 0xFFFFFFF0)
	if _, err := encodeDIBToPNG(badSize); err == nil {
		t.Fatal("expected error for overflow biSize")
	}

	badClr := make([]byte, 64)
	binary.LittleEndian.PutUint32(badClr[0:4], 40)
	binary.LittleEndian.PutUint32(badClr[4:8], 1)
	binary.LittleEndian.PutUint32(badClr[8:12], 1)
	binary.LittleEndian.PutUint16(badClr[14:16], 32)
	binary.LittleEndian.PutUint32(badClr[32:36], 0x40000000)
	if _, err := encodeDIBToPNG(badClr); err == nil {
		t.Fatal("expected error for overflow clrUsed")
	}
}

func TestCompleteInputPrefixFrameBoundaries(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want int
	}{
		{name: "plain_ascii", in: "hello world", want: 11},
		{name: "lone_esc", in: "\x1b", want: 0},
		{name: "text_then_lone_esc", in: "abc\x1b", want: 3},
		{name: "partial_osc_opener", in: "\x1b]877;ts", want: 0},
		{name: "partial_osc_body", in: "\x1b]877;tsp;e;{\"ev\":\"ack\"", want: 0},
		{name: "complete_osc_bel", in: "\x1b]877;tsp;e;{\"ev\":\"ack\"}\x07", want: 25},
		{name: "partial_osc_st_esc", in: "\x1b]877;tsp;e;{\"ev\":\"ack\"}\x1b", want: 0},
		{name: "complete_osc_st", in: "\x1b]877;tsp;e;{\"ev\":\"ack\"}\x1b\\", want: 26},
		{name: "keystrokes_plus_partial_osc", in: "hi!\x1b]877;tsp;e;{\"ev\":", want: 3},
		{name: "keystrokes_plus_complete_osc_plus_partial_apc", in: "k\x1b]877;tsp;e;{}\x07\x1b_tsp;e;{\"s\":2", want: 16},
		{name: "partial_apc_opener", in: "\x1b_ts", want: 0},
		{name: "partial_apc_st_esc", in: "\x1b_tsp;r;{\"tern\":1}\x1b", want: 0},
		{name: "complete_apc_st", in: "\x1b_tsp;r;{\"tern\":1}\x1b\\", want: 20},
		{name: "partial_csi_intro", in: "\x1b[", want: 0},
		{name: "partial_csi_params", in: "x\x1b[97;1", want: 1},
		{name: "complete_csi_kitty", in: "x\x1b[97;1u", want: 8},
		{name: "partial_ss3", in: "\x1bO", want: 0},
		{name: "complete_ss3", in: "\x1bOP", want: 3},
		{name: "esc_before_partial_osc", in: "\x1b\x1b]877;tsp;e;{", want: 1},
		{name: "partial_utf8_tail", in: "ok\xe4\xbd", want: 2},
		{name: "complete_utf8", in: "ok\xe4\xbd\xa0", want: 5},
	}

	for _, tc := range cases {
		if got := completeInputPrefix([]byte(tc.in)); got != tc.want {
			t.Fatalf("%s: completeInputPrefix(%q) = %d, want %d", tc.name, tc.in, got, tc.want)
		}
	}
}

type scriptedChunk struct {
	delay time.Duration
	data  string
}

func newScriptedConsoleReader(window time.Duration, script []scriptedChunk) *batchConsoleReader {
	var (
		mu    sync.Mutex
		queue []string
	)
	wake := make(chan struct{}, 16)

	r := &batchConsoleReader{
		coalesceWindow: window,
		pollSliceMs:    2,
	}
	r.waitFn = func(timeoutMs uint32) (bool, bool, error) {
		r.mu.Lock()
		closed := r.closed
		r.mu.Unlock()
		if closed {
			return false, true, nil
		}
		mu.Lock()
		ready := len(queue) > 0
		mu.Unlock()
		if ready {
			return true, false, nil
		}
		if timeoutMs == 0xffffffff {
			<-wake
		} else {
			select {
			case <-wake:
			case <-time.After(time.Duration(timeoutMs) * time.Millisecond):
				return false, false, nil
			}
		}
		r.mu.Lock()
		closed = r.closed
		r.mu.Unlock()
		if closed {
			return false, true, nil
		}
		return true, false, nil
	}
	r.drainFn = func() error {
		mu.Lock()
		batches := append([]string(nil), queue...)
		queue = nil
		mu.Unlock()
		if len(batches) == 0 {
			return nil
		}
		r.mu.Lock()
		for _, b := range batches {
			r.pending.WriteString(b)
		}
		r.mu.Unlock()
		return nil
	}

	go func() {
		for _, step := range script {
			if step.delay > 0 {
				time.Sleep(step.delay)
			}
			mu.Lock()
			queue = append(queue, step.data)
			mu.Unlock()
			select {
			case wake <- struct{}{}:
			default:
			}
		}
	}()
	return r
}

func TestBatchConsoleReaderCoalescesSplitOSCAndAPCWithoutLeaking(t *testing.T) {
	oscFrame := "\x1b]877;tsp;e;{\"ev\":\"ack\",\"sf\":\"1\",\"s\":7}\x07"
	apcFrame := "\x1b_tsp;e;{\"ev\":\"ack\",\"sf\":\"1\",\"s\":8}\x1b\\"

	r := newScriptedConsoleReader(20*time.Millisecond, []scriptedChunk{
		// 1. Split OSC right after lone ESC, mid-opener, and mid-JSON:
		{delay: 0, data: "\x1b"},
		{delay: 3 * time.Millisecond, data: "]877;ts"},
		{delay: 3 * time.Millisecond, data: "p;e;{\"ev\":\"ack\",\"sf\":\"1\",\"s\":7}\x07"},
		// 2. Normal keystrokes + split ST-terminated APC in the same batch,
		//    including a split between `\x1b` and `\\` of ST!
		{delay: 5 * time.Millisecond, data: "hello\x1b_tsp;e;{\"ev\":"},
		{delay: 3 * time.Millisecond, data: "\"ack\",\"sf\":\"1\",\"s\":8}\x1b"},
		{delay: 3 * time.Millisecond, data: "\\"},
	})
	defer r.Close()

	buf := make([]byte, 4096)

	// Read 1 must deliver the entire coalesced OSC frame atomically.
	n1, err := r.Read(buf)
	if err != nil {
		t.Fatalf("Read 1 failed: %v", err)
	}
	if got := string(buf[:n1]); got != oscFrame {
		t.Fatalf("Read 1 = %q, want full OSC frame %q", got, oscFrame)
	}

	// Read 2 must emit ONLY the complete leading keystrokes "hello" immediately,
	// holding the incomplete APC tail in r.pending.
	n2, err := r.Read(buf)
	if err != nil {
		t.Fatalf("Read 2 failed: %v", err)
	}
	if got := string(buf[:n2]); got != "hello" {
		t.Fatalf("Read 2 = %q, want leading keystrokes %q", got, "hello")
	}

	// Read 3 must deliver the entire coalesced APC frame atomically.
	n3, err := r.Read(buf)
	if err != nil {
		t.Fatalf("Read 3 failed: %v", err)
	}
	if got := string(buf[:n3]); got != apcFrame {
		t.Fatalf("Read 3 = %q, want full APC frame %q", got, apcFrame)
	}

	// End-to-end check through tern.Parser: simulating a Flush() between every
	// Read must produce exact keys "hello" and 2 Ack events with zero leaked JSON!
	var parser tern.Parser
	var gotKeys bytes.Buffer
	ackCount := 0
	for _, chunk := range [][]byte{[]byte(oscFrame), []byte("hello"), []byte(apcFrame)} {
		items := append(parser.Feed(chunk), parser.Flush()...)
		for _, it := range items {
			if it.Keys != nil {
				gotKeys.Write(it.Keys)
			}
			if it.Event != nil {
				ackCount++
			}
		}
	}
	if gotKeys.String() != "hello" || ackCount != 2 {
		t.Fatalf("tern.Parser decoded keys=%q acks=%d, want keys=\"hello\" acks=2", gotKeys.String(), ackCount)
	}
}

func TestBatchConsoleReaderFlushesBareEscapeCleanly(t *testing.T) {
	r := newScriptedConsoleReader(18*time.Millisecond, []scriptedChunk{
		{delay: 0, data: "\x1b"},
	})
	defer r.Close()

	start := time.Now()
	buf := make([]byte, 64)
	n, err := r.Read(buf)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Read bare Esc failed: %v", err)
	}
	if string(buf[:n]) != "\x1b" {
		t.Fatalf("Read bare Esc = %q, want \"\\x1b\"", string(buf[:n]))
	}
	if elapsed < 12*time.Millisecond || elapsed > 200*time.Millisecond {
		t.Fatalf("unexpected bare Esc flush latency: %v", elapsed)
	}

	// Verify Close() unblocks an idle Read with io.EOF.
	go func() {
		time.Sleep(5 * time.Millisecond)
		_ = r.Close()
	}()
	// Trigger wake on close for the scripted reader by closing and checking EOF on next call.
	_ = r.Close()
	if n, err := r.Read(buf); err != io.EOF || n != 0 {
		t.Fatalf("after Close: Read = (%d, %v), want (0, io.EOF)", n, err)
	}
}
