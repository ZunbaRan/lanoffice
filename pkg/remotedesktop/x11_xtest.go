package remotedesktop

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"
)

const (
	xEventKeyPress      = 2
	xEventKeyRelease    = 3
	xEventButtonPress   = 4
	xEventButtonRelease = 5
	xEventMotionNotify  = 6
)

type x11KeyEntry struct {
	keycode   byte
	needShift bool
}

// x11TestClient speaks the native X11 wire protocol + XTEST extension directly over
// `/tmp/.X11-unix/X<N>`, reading exact root screen geometry and keyboard mapping, and injecting
// mouse motion, clicks, scroll wheel, and keyboard events in ~20 µs with zero process forks.
type x11TestClient struct {
	conn        net.Conn
	display     string
	xtestOpcode byte
	rootWidth   int
	rootHeight  int
	keyMap      map[uint32]x11KeyEntry
	shiftCode   byte
	ctrlCode    byte
	altCode     byte
	metaCode    byte
}

func dialX11TestClient(display, xauthPath string) (*x11TestClient, error) {
	dispNum := strings.TrimPrefix(strings.TrimSpace(display), ":")
	if dot := strings.IndexByte(dispNum, '.'); dot >= 0 {
		dispNum = dispNum[:dot]
	}
	if dispNum == "" {
		return nil, errors.New("empty X11 display")
	}

	sockPath := "/tmp/.X11-unix/X" + dispNum
	conn, err := net.DialTimeout("unix", sockPath, 1500*time.Millisecond)
	if err != nil {
		return nil, err
	}

	cookie := readMITCookieForDisplay(xauthPath, dispNum)
	setup, err := x11HandshakeFull(conn, cookie)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	rootW, rootH := setup.rootWidth, setup.rootHeight

	opcode, err := x11QueryXTestOpcode(conn)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}

	km, shiftC, ctrlC, altC, metaC := x11LoadKeyboardMapping(conn, setup.minKeycode, setup.maxKeycode)

	// Drain any async X11 events/errors in background so the socket recv buffer never fills
	go func() {
		buf := make([]byte, 512)
		for {
			if _, rErr := conn.Read(buf); rErr != nil {
				return
			}
		}
	}()

	return &x11TestClient{
		conn:        conn,
		display:     display,
		xtestOpcode: opcode,
		rootWidth:   rootW,
		rootHeight:  rootH,
		keyMap:      km,
		shiftCode:   shiftC,
		ctrlCode:    ctrlC,
		altCode:     altC,
		metaCode:    metaC,
	}, nil
}

func (c *x11TestClient) Close() {
	if c != nil && c.conn != nil {
		_ = c.conn.Close()
	}
}

func (c *x11TestClient) FakeMotion(x, y int) error {
	return c.sendFakeInput(xEventMotionNotify, 0, int16(x), int16(y))
}

func (c *x11TestClient) FakeButton(button byte, press bool) error {
	ev := byte(xEventButtonRelease)
	if press {
		ev = xEventButtonPress
	}
	return c.sendFakeInput(ev, button, 0, 0)
}

func (c *x11TestClient) FakeKey(keycode byte, press bool) error {
	if keycode == 0 {
		return errors.New("zero keycode")
	}
	ev := byte(xEventKeyRelease)
	if press {
		ev = xEventKeyPress
	}
	return c.sendFakeInput(ev, keycode, 0, 0)
}

// FakeKeyCombo injects a key or ASCII character directly via XTEST in ~20 µs (no xdotool fork!).
// Returns true if handled natively, false if caller should fall back to xdotool (e.g. non-ASCII CJK).
func (c *x11TestClient) FakeKeyCombo(ev InputEvent) (bool, error) {
	if c == nil || len(c.keyMap) == 0 {
		return false, nil
	}
	sym, ok := jsKeyToX11KeySym(ev.Key)
	if !ok {
		return false, nil
	}
	ent, found := c.keyMap[sym]
	if !found || ent.keycode == 0 {
		return false, nil
	}

	needShift := ev.Shift || ent.needShift
	var mods []byte
	if ev.Ctrl && c.ctrlCode != 0 {
		mods = append(mods, c.ctrlCode)
	}
	if ev.Alt && c.altCode != 0 {
		mods = append(mods, c.altCode)
	}
	if ev.Meta && c.metaCode != 0 {
		mods = append(mods, c.metaCode)
	}
	if needShift && c.shiftCode != 0 {
		mods = append(mods, c.shiftCode)
	}

	for _, m := range mods {
		if err := c.FakeKey(m, true); err != nil {
			return true, err
		}
	}
	if err := c.FakeKey(ent.keycode, true); err != nil {
		return true, err
	}
	if err := c.FakeKey(ent.keycode, false); err != nil {
		return true, err
	}
	for i := len(mods) - 1; i >= 0; i-- {
		if err := c.FakeKey(mods[i], false); err != nil {
			return true, err
		}
	}
	return true, nil
}

// FakeTypeASCII injects a pure-ASCII string directly via XTEST (~20 µs/char).
// Returns false if any character is non-ASCII or unmapped so caller falls back to xdotool.
func (c *x11TestClient) FakeTypeASCII(text string) (bool, error) {
	if c == nil || len(c.keyMap) == 0 || text == "" {
		return false, nil
	}
	type step struct {
		code  byte
		shift bool
	}
	steps := make([]step, 0, len(text))
	for _, r := range text {
		if r < 0x20 || r > 0x7E {
			return false, nil
		}
		ent, ok := c.keyMap[uint32(r)]
		if !ok || ent.keycode == 0 {
			return false, nil
		}
		steps = append(steps, step{code: ent.keycode, shift: ent.needShift})
	}
	for _, st := range steps {
		if st.shift && c.shiftCode != 0 {
			if err := c.FakeKey(c.shiftCode, true); err != nil {
				return true, err
			}
		}
		if err := c.FakeKey(st.code, true); err != nil {
			return true, err
		}
		if err := c.FakeKey(st.code, false); err != nil {
			return true, err
		}
		if st.shift && c.shiftCode != 0 {
			if err := c.FakeKey(c.shiftCode, false); err != nil {
				return true, err
			}
		}
	}
	return true, nil
}

func x11LoadKeyboardMapping(conn net.Conn, minCode, maxCode byte) (km map[uint32]x11KeyEntry, shiftCode, ctrlCode, altCode, metaCode byte) {
	km = map[uint32]x11KeyEntry{}
	if minCode == 0 || maxCode < minCode {
		return km, 0, 0, 0, 0
	}
	count := int(maxCode) - int(minCode) + 1
	if count > 248 {
		count = 248
	}
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	defer func() { _ = conn.SetDeadline(time.Time{}) }()

	var req [8]byte
	req[0] = 101 // Core X11 GetKeyboardMapping
	binary.LittleEndian.PutUint16(req[2:4], 2)
	req[4] = minCode
	req[5] = byte(count)
	if _, err := conn.Write(req[:]); err != nil {
		return km, 0, 0, 0, 0
	}
	var hdr [32]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil || hdr[0] != 1 {
		return km, 0, 0, 0, 0
	}
	symsPerCode := int(hdr[1])
	bodyLen := int(binary.LittleEndian.Uint32(hdr[4:8])) * 4
	body := make([]byte, bodyLen)
	if bodyLen > 0 {
		if _, err := io.ReadFull(conn, body); err != nil {
			return km, 0, 0, 0, 0
		}
	}
	if symsPerCode < 1 {
		return km, 0, 0, 0, 0
	}
	for i := 0; i < count; i++ {
		code := minCode + byte(i)
		baseOff := i * symsPerCode * 4
		if baseOff+4 > len(body) {
			break
		}
		s0 := binary.LittleEndian.Uint32(body[baseOff : baseOff+4])
		if s0 != 0 {
			if _, exists := km[s0]; !exists {
				km[s0] = x11KeyEntry{keycode: code, needShift: false}
			}
			switch s0 {
			case 0xFFE1: // Shift_L
				if shiftCode == 0 {
					shiftCode = code
				}
			case 0xFFE3: // Control_L
				if ctrlCode == 0 {
					ctrlCode = code
				}
			case 0xFFE9: // Alt_L
				if altCode == 0 {
					altCode = code
				}
			case 0xFFEB: // Super_L
				if metaCode == 0 {
					metaCode = code
				}
			}
		}
		if symsPerCode >= 2 && baseOff+8 <= len(body) {
			s1 := binary.LittleEndian.Uint32(body[baseOff+4 : baseOff+8])
			if s1 != 0 && s1 != s0 {
				if _, exists := km[s1]; !exists {
					km[s1] = x11KeyEntry{keycode: code, needShift: true}
				}
			}
		}
	}
	return km, shiftCode, ctrlCode, altCode, metaCode
}

func jsKeyToX11KeySym(k string) (uint32, bool) {
	if len(k) == 1 && k[0] >= 0x20 && k[0] <= 0x7E {
		return uint32(k[0]), true
	}
	switch k {
	case "Enter":
		return 0xFF0D, true
	case "Backspace":
		return 0xFF08, true
	case "Tab":
		return 0xFF09, true
	case "Escape":
		return 0xFF1B, true
	case "Delete":
		return 0xFFFF, true
	case "Insert":
		return 0xFF63, true
	case "Home":
		return 0xFF50, true
	case "End":
		return 0xFF57, true
	case "PageUp":
		return 0xFF55, true
	case "PageDown":
		return 0xFF56, true
	case "ArrowLeft":
		return 0xFF51, true
	case "ArrowUp":
		return 0xFF52, true
	case "ArrowRight":
		return 0xFF53, true
	case "ArrowDown":
		return 0xFF54, true
	case " ":
		return 0x0020, true
	case "F1":
		return 0xFFBE, true
	case "F2":
		return 0xFFBF, true
	case "F3":
		return 0xFFC0, true
	case "F4":
		return 0xFFC1, true
	case "F5":
		return 0xFFC2, true
	case "F6":
		return 0xFFC3, true
	case "F7":
		return 0xFFC4, true
	case "F8":
		return 0xFFC5, true
	case "F9":
		return 0xFFC6, true
	case "F10":
		return 0xFFC7, true
	case "F11":
		return 0xFFC8, true
	case "F12":
		return 0xFFC9, true
	}
	return 0, false
}

func (c *x11TestClient) sendFakeInput(evType, detail byte, rootX, rootY int16) error {
	var pkt [36]byte
	pkt[0] = c.xtestOpcode
	pkt[1] = 2 // X_XTestFakeInput
	binary.LittleEndian.PutUint16(pkt[2:4], 9)
	pkt[4] = evType
	pkt[5] = detail
	// bytes 8..11: time = CurrentTime (0)
	// bytes 12..15: root = None (0 -> current screen's root window)
	binary.LittleEndian.PutUint16(pkt[24:26], uint16(rootX))
	binary.LittleEndian.PutUint16(pkt[26:28], uint16(rootY))
	_ = c.conn.SetWriteDeadline(time.Now().Add(300 * time.Millisecond))
	_, err := c.conn.Write(pkt[:])
	return err
}

func x11Handshake(conn net.Conn, cookie []byte) (int, int, error) {
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	defer func() { _ = conn.SetDeadline(time.Time{}) }()

	var authName []byte
	if len(cookie) > 0 {
		authName = []byte("MIT-MAGIC-COOKIE-1")
	}
	padLen := func(n int) int { return (4 - (n % 4)) % 4 }

	var req bytes.Buffer
	req.WriteByte('l') // little-endian
	req.WriteByte(0)
	_ = binary.Write(&req, binary.LittleEndian, uint16(11))
	_ = binary.Write(&req, binary.LittleEndian, uint16(0))
	_ = binary.Write(&req, binary.LittleEndian, uint16(len(authName)))
	_ = binary.Write(&req, binary.LittleEndian, uint16(len(cookie)))
	_ = binary.Write(&req, binary.LittleEndian, uint16(0))
	if len(authName) > 0 {
		req.Write(authName)
		req.Write(make([]byte, padLen(len(authName))))
		req.Write(cookie)
		req.Write(make([]byte, padLen(len(cookie))))
	}
	if _, err := conn.Write(req.Bytes()); err != nil {
		return 0, 0, err
	}

	var hdr [8]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return 0, 0, err
	}
	status := hdr[0]
	addWords := binary.LittleEndian.Uint16(hdr[6:8])
	body := make([]byte, int(addWords)*4)
	if len(body) > 0 {
		if _, err := io.ReadFull(conn, body); err != nil {
			return 0, 0, err
		}
	}
	if status != 1 {
		reasonLen := int(hdr[1])
		if reasonLen > len(body) {
			reasonLen = len(body)
		}
		return 0, 0, fmt.Errorf("X11 setup rejected (status=%d): %s", status, strings.TrimSpace(string(body[:reasonLen])))
	}
	w, h := parseX11SetupGeometry(body)
	return w, h, nil
}

// parseX11SetupGeometry reads SCREEN[0].width_in_pixels and height_in_pixels from an X11 Connection Setup reply body.
func parseX11SetupGeometry(body []byte) (int, int) {
	if len(body) < 32 {
		return 0, 0
	}
	vendorLen := int(binary.LittleEndian.Uint16(body[16:18]))
	numRoots := int(body[20])
	numFormats := int(body[21])
	if numRoots < 1 {
		return 0, 0
	}
	vendorPadded := (vendorLen + 3) &^ 3
	screenOffset := 32 + vendorPadded + numFormats*8
	if len(body) < screenOffset+24 {
		return 0, 0
	}
	w := int(binary.LittleEndian.Uint16(body[screenOffset+20 : screenOffset+22]))
	h := int(binary.LittleEndian.Uint16(body[screenOffset+22 : screenOffset+24]))
	return w, h
}

func x11QueryXTestOpcode(conn net.Conn) (byte, error) {
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	defer func() { _ = conn.SetDeadline(time.Time{}) }()

	// Core X11 QueryExtension (opcode 98) for "XTEST"
	var q [16]byte
	q[0] = 98
	binary.LittleEndian.PutUint16(q[2:4], 4)
	binary.LittleEndian.PutUint16(q[4:6], 5)
	copy(q[8:13], "XTEST")
	if _, err := conn.Write(q[:]); err != nil {
		return 0, err
	}
	var rep [32]byte
	if _, err := io.ReadFull(conn, rep[:]); err != nil {
		return 0, err
	}
	if rep[0] != 1 || rep[8] == 0 || rep[9] == 0 {
		return 0, errors.New("XTEST extension not available on X server")
	}
	opcode := rep[9]

	// XTestGetVersion (minor 0, version 2.2)
	var gv [8]byte
	gv[0] = opcode
	gv[1] = 0
	binary.LittleEndian.PutUint16(gv[2:4], 2)
	gv[4] = 2
	binary.LittleEndian.PutUint16(gv[6:8], 2)
	if _, err := conn.Write(gv[:]); err != nil {
		return 0, err
	}
	if _, err := io.ReadFull(conn, rep[:]); err != nil {
		return 0, err
	}
	if rep[0] != 1 {
		return 0, errors.New("XTestGetVersion failed")
	}
	return opcode, nil
}

func readFirstMITCookie(path string) []byte {
	return readMITCookieForDisplay(path, "")
}

// readMITCookieForDisplay parses the 16-byte MIT-MAGIC-COOKIE-1 matching dispNum (falling back to
// wildcard or first entry) from a standard binary `.Xauthority` file.
func readMITCookieForDisplay(path, dispNum string) []byte {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil || len(b) < 12 {
		return nil
	}
	r := bytes.NewReader(b)
	readBytes := func() ([]byte, error) {
		var n uint16
		if err := binary.Read(r, binary.BigEndian, &n); err != nil {
			return nil, err
		}
		if int(n) > r.Len() {
			return nil, io.ErrUnexpectedEOF
		}
		out := make([]byte, int(n))
		_, err := io.ReadFull(r, out)
		return out, err
	}

	var wildMatch, firstMatch []byte
	for r.Len() >= 4 {
		var family uint16
		if binary.Read(r, binary.BigEndian, &family) != nil {
			break
		}
		if _, err := readBytes(); err != nil { // address
			break
		}
		recDisp, err := readBytes() // display number
		if err != nil {
			break
		}
		name, err := readBytes()
		if err != nil {
			break
		}
		data, err := readBytes()
		if err != nil {
			break
		}
		if string(name) == "MIT-MAGIC-COOKIE-1" && len(data) > 0 {
			if dispNum != "" && string(recDisp) == dispNum {
				return data
			}
			if len(recDisp) == 0 && wildMatch == nil {
				wildMatch = data
			}
			if firstMatch == nil {
				firstMatch = data
			}
		}
	}
	if wildMatch != nil {
		return wildMatch
	}
	return firstMatch
}
