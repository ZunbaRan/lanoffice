package remotedesktop

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type x11SetupInfo struct {
	resourceIDBase uint32
	resourceIDMask uint32
	rootWindow     uint32
	rootWidth      int
	rootHeight     int
	rootDepth      byte
	minKeycode     byte
	maxKeycode     byte
}

func x11HandshakeFull(conn net.Conn, cookie []byte) (x11SetupInfo, error) {
	return x11HandshakeFullBuffered(conn, conn, cookie)
}

func x11HandshakeFullBuffered(conn net.Conn, rd io.Reader, cookie []byte) (x11SetupInfo, error) {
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
		return x11SetupInfo{}, err
	}

	var hdr [8]byte
	if _, err := io.ReadFull(rd, hdr[:]); err != nil {
		return x11SetupInfo{}, err
	}
	status := hdr[0]
	addWords := binary.LittleEndian.Uint16(hdr[6:8])
	body := make([]byte, int(addWords)*4)
	if len(body) > 0 {
		if _, err := io.ReadFull(rd, body); err != nil {
			return x11SetupInfo{}, err
		}
	}
	if status != 1 {
		reasonLen := int(hdr[1])
		if reasonLen > len(body) {
			reasonLen = len(body)
		}
		return x11SetupInfo{}, fmt.Errorf("X11 setup rejected (status=%d): %s", status, strings.TrimSpace(string(body[:reasonLen])))
	}
	if len(body) < 32 {
		return x11SetupInfo{}, errors.New("short X11 setup reply")
	}

	info := x11SetupInfo{
		resourceIDBase: binary.LittleEndian.Uint32(body[4:8]),
		resourceIDMask: binary.LittleEndian.Uint32(body[8:12]),
		minKeycode:     body[26],
		maxKeycode:     body[27],
	}
	vendorLen := int(binary.LittleEndian.Uint16(body[16:18]))
	numRoots := int(body[20])
	numFormats := int(body[21])
	if numRoots < 1 {
		return info, errors.New("X11 server reported zero root screens")
	}
	vendorPadded := (vendorLen + 3) &^ 3
	screenOffset := 32 + vendorPadded + numFormats*8
	if len(body) < screenOffset+40 {
		return info, errors.New("truncated X11 SCREEN descriptor")
	}
	info.rootWindow = binary.LittleEndian.Uint32(body[screenOffset : screenOffset+4])
	info.rootWidth = int(binary.LittleEndian.Uint16(body[screenOffset+20 : screenOffset+22]))
	info.rootHeight = int(binary.LittleEndian.Uint16(body[screenOffset+22 : screenOffset+24]))
	info.rootDepth = body[screenOffset+38]
	return info, nil
}

// x11ReadReply32 reads the next 32-byte X11 Reply packet from br, transparently skipping any
// asynchronous 32-byte X11 events (hdr[0] >= 2) so async notifications never desynchronize replies.
func x11ReadReply32(br *bufio.Reader, opName string) ([32]byte, error) {
	var pkt [32]byte
	for {
		if _, err := io.ReadFull(br, pkt[:]); err != nil {
			return pkt, err
		}
		switch pkt[0] {
		case 1: // X11 Reply
			return pkt, nil
		case 0: // X11 Error
			return pkt, fmt.Errorf("X11 %s error code=%d major=%d minor=%d",
				opName, pkt[1], pkt[10], binary.LittleEndian.Uint16(pkt[8:10]))
		default:
			// Async 32-byte X11 event (e.g. DamageNotify or XFixesCursorNotify); keep reading for Reply.
		}
	}
}

func x11QueryExtension(conn net.Conn, br *bufio.Reader, name string) (present bool, majorOpcode byte, firstEvent byte, err error) {
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	defer func() { _ = conn.SetDeadline(time.Time{}) }()

	nameBytes := []byte(name)
	pad := (4 - (len(nameBytes) % 4)) % 4
	reqLen := 8 + len(nameBytes) + pad
	req := make([]byte, reqLen)
	req[0] = 98 // QueryExtension
	binary.LittleEndian.PutUint16(req[2:4], uint16(reqLen/4))
	binary.LittleEndian.PutUint16(req[4:6], uint16(len(nameBytes)))
	copy(req[8:], nameBytes)
	if _, err := conn.Write(req); err != nil {
		return false, 0, 0, err
	}
	rep, err := x11ReadReply32(br, "QueryExtension("+name+")")
	if err != nil {
		return false, 0, 0, err
	}
	return rep[8] != 0, rep[9], rep[10], nil
}

// x11CaptureClient speaks native X11 wire protocol (zero CGo, zero ffmpeg) over `/tmp/.X11-unix/X<N>`:
//   - Dedicated request connection for Core X11 GetImage (ZPixmap 32-bit BGRX) + XFixesGetCursorImage
//   - Dedicated async event connection for XDamage dirty-rect notifications + XFixes cursor-change alerts
type x11CaptureClient struct {
	reqConn   net.Conn
	reqReader *bufio.Reader
	evConn    net.Conn
	evReader  *bufio.Reader
	info      x11SetupInfo

	xfixesOpcode byte
	hasXFixes    bool

	damageOpcode     byte
	damageFirstEvent byte
	damageXID        uint32
	hasDamage        bool

	xfixesFirstEvent byte

	mu              sync.Mutex
	closed          bool
	dirtyValid      bool
	dirtyX0         int
	dirtyY0         int
	dirtyX1         int
	dirtyY1         int
	cursorDirty     bool
	lastCursorSer   uint32
	eventWakeCh     chan struct{}
	fullFrameBuf    []byte
	scratchReplyBuf []byte
}

func resolveX11SocketPath(display string) (sockPath string, dispNum string, err error) {
	trimmed := strings.TrimSpace(display)
	if trimmed == "" {
		return "", "", errors.New("empty X11 display")
	}
	// Support custom unix socket path in unit tests (`unix:/path/to/sock`) as well as standard `:N` / `:N.0`
	if strings.HasPrefix(trimmed, "unix:") {
		p := strings.TrimPrefix(trimmed, "unix:")
		return p, "0", nil
	}
	if filepath.IsAbs(trimmed) {
		if _, sErr := os.Stat(trimmed); sErr == nil {
			return trimmed, "0", nil
		}
	}
	dispNum = strings.TrimPrefix(trimmed, ":")
	if dot := strings.IndexByte(dispNum, '.'); dot >= 0 {
		dispNum = dispNum[:dot]
	}
	if dispNum == "" {
		return "", "", errors.New("empty X11 display number")
	}
	return "/tmp/.X11-unix/X" + dispNum, dispNum, nil
}

func dialX11CaptureClient(display, xauthPath string) (*x11CaptureClient, error) {
	sockPath, dispNum, err := resolveX11SocketPath(display)
	if err != nil {
		return nil, err
	}
	cookie := readMITCookieForDisplay(xauthPath, dispNum)

	reqConn, err := net.DialTimeout("unix", sockPath, 1500*time.Millisecond)
	if err != nil {
		return nil, err
	}
	reqReader := bufio.NewReaderSize(reqConn, 256*1024)
	info, err := x11HandshakeFullBuffered(reqConn, reqReader, cookie)
	if err != nil {
		_ = reqConn.Close()
		return nil, err
	}

	c := &x11CaptureClient{
		reqConn:      reqConn,
		reqReader:    reqReader,
		info:         info,
		cursorDirty:  true,
		eventWakeCh:  make(chan struct{}, 1),
		fullFrameBuf: make([]byte, info.rootWidth*info.rootHeight*4),
	}

	// Enable XFIXES on request connection for XFixesGetCursorImage
	if ok, op, _, qErr := x11QueryExtension(reqConn, reqReader, "XFIXES"); qErr == nil && ok {
		if x11XFixesQueryVersion(reqConn, reqReader, op) == nil {
			c.xfixesOpcode = op
			c.hasXFixes = true
		}
	}

	// Open second X11 connection strictly for async XDamage + XFixesCursorNotify events.
	// CRITICAL: complete ALL synchronous request/reply negotiations (QueryExtension + QueryVersion)
	// BEFORE issuing any event-emitting void requests (DamageCreate, XFixesSelectCursorInput), and
	// reuse the exact same bufio.Reader in eventLoop() so the initial DamageNotify event is never lost!
	if evConn, eErr := net.DialTimeout("unix", sockPath, 1500*time.Millisecond); eErr == nil {
		evReader := bufio.NewReaderSize(evConn, 32*1024)
		if evInfo, hErr := x11HandshakeFullBuffered(evConn, evReader, cookie); hErr == nil {
			c.evConn = evConn
			c.evReader = evReader

			var (
				dmgReady bool
				dmgOp    byte
				dmgEv    byte
				xfReady  bool
				xfOp     byte
				xfEv     byte
			)
			if ok, op, firstEv, qErr := x11QueryExtension(evConn, evReader, "DAMAGE"); qErr == nil && ok {
				if x11DamageQueryVersion(evConn, evReader, op) == nil {
					dmgReady = true
					dmgOp = op
					dmgEv = firstEv
				}
			}
			if ok, op, firstEv, qErr := x11QueryExtension(evConn, evReader, "XFIXES"); qErr == nil && ok {
				if x11XFixesQueryVersion(evConn, evReader, op) == nil {
					xfReady = true
					xfOp = op
					xfEv = firstEv
				}
			}

			// Now subscribe to async events (void requests only from this point on)
			if dmgReady {
				xid := evInfo.resourceIDBase | (1 & evInfo.resourceIDMask)
				if xid == evInfo.resourceIDBase {
					xid = evInfo.resourceIDBase | 1
				}
				if x11DamageCreate(evConn, dmgOp, xid, evInfo.rootWindow) == nil {
					c.damageOpcode = dmgOp
					c.damageFirstEvent = dmgEv
					c.damageXID = xid
					c.hasDamage = true
				}
			}
			if xfReady {
				if x11XFixesSelectCursorInput(evConn, xfOp, evInfo.rootWindow) == nil {
					c.xfixesFirstEvent = xfEv
				}
			}

			if c.hasDamage || c.xfixesFirstEvent != 0 {
				go c.eventLoop()
			} else {
				_ = evConn.Close()
				c.evConn = nil
				c.evReader = nil
			}
		} else {
			_ = evConn.Close()
		}
	}

	return c, nil
}

func x11XFixesQueryVersion(conn net.Conn, br *bufio.Reader, opcode byte) error {
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	defer func() { _ = conn.SetDeadline(time.Time{}) }()
	var req [12]byte
	req[0] = opcode
	req[1] = 0 // XFixesQueryVersion
	binary.LittleEndian.PutUint16(req[2:4], 3)
	binary.LittleEndian.PutUint32(req[4:8], 4)
	binary.LittleEndian.PutUint32(req[8:12], 0)
	if _, err := conn.Write(req[:]); err != nil {
		return err
	}
	_, err := x11ReadReply32(br, "XFixesQueryVersion")
	return err
}

func x11XFixesSelectCursorInput(conn net.Conn, opcode byte, root uint32) error {
	var req [12]byte
	req[0] = opcode
	req[1] = 3 // XFixesSelectCursorInput
	binary.LittleEndian.PutUint16(req[2:4], 3)
	binary.LittleEndian.PutUint32(req[4:8], root)
	binary.LittleEndian.PutUint32(req[8:12], 1) // XFixesDisplayCursorNotifyMask
	_, err := conn.Write(req[:])
	return err
}

func x11DamageQueryVersion(conn net.Conn, br *bufio.Reader, opcode byte) error {
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	defer func() { _ = conn.SetDeadline(time.Time{}) }()
	var qv [12]byte
	qv[0] = opcode
	qv[1] = 0 // DamageQueryVersion
	binary.LittleEndian.PutUint16(qv[2:4], 3)
	binary.LittleEndian.PutUint32(qv[4:8], 1)
	binary.LittleEndian.PutUint32(qv[8:12], 1)
	if _, err := conn.Write(qv[:]); err != nil {
		return err
	}
	_, err := x11ReadReply32(br, "DamageQueryVersion")
	return err
}

func x11DamageCreate(conn net.Conn, opcode byte, damageXID, root uint32) error {
	var cr [16]byte
	cr[0] = opcode
	cr[1] = 1 // DamageCreate
	binary.LittleEndian.PutUint16(cr[2:4], 4)
	binary.LittleEndian.PutUint32(cr[4:8], damageXID)
	binary.LittleEndian.PutUint32(cr[8:12], root)
	// Use DamageReportDeltaRectangles (1) instead of DamageReportBoundingBox (2):
	// DeltaRectangles emits a DamageNotify for every newly damaged region (not only when the
	// overall bounding box expands), eliminating any possibility of a full-screen box silencing updates!
	cr[12] = 1 // DamageReportDeltaRectangles
	_, err := conn.Write(cr[:])
	return err
}

func (c *x11CaptureClient) eventLoop() {
	br := c.evReader
	if br == nil {
		br = bufio.NewReaderSize(c.evConn, 16*1024)
	}
	var ev [32]byte
	for {
		if _, err := io.ReadFull(br, ev[:]); err != nil {
			return
		}
		evType := ev[0] & 0x7F
		if c.hasDamage && evType == c.damageFirstEvent {
			ax := int(int16(binary.LittleEndian.Uint16(ev[16:18])))
			ay := int(int16(binary.LittleEndian.Uint16(ev[18:20])))
			aw := int(binary.LittleEndian.Uint16(ev[20:22]))
			ah := int(binary.LittleEndian.Uint16(ev[22:24]))
			if aw <= 0 || ah <= 0 {
				ax, ay, aw, ah = 0, 0, c.info.rootWidth, c.info.rootHeight
			}
			x0 := maxInt(0, ax)
			y0 := maxInt(0, ay)
			x1 := minInt(c.info.rootWidth, ax+aw)
			y1 := minInt(c.info.rootHeight, ay+ah)
			if x1 > x0 && y1 > y0 {
				c.mu.Lock()
				if !c.dirtyValid {
					c.dirtyX0, c.dirtyY0, c.dirtyX1, c.dirtyY1 = x0, y0, x1, y1
					c.dirtyValid = true
				} else {
					if x0 < c.dirtyX0 {
						c.dirtyX0 = x0
					}
					if y0 < c.dirtyY0 {
						c.dirtyY0 = y0
					}
					if x1 > c.dirtyX1 {
						c.dirtyX1 = x1
					}
					if y1 > c.dirtyY1 {
						c.dirtyY1 = y1
					}
				}
				c.mu.Unlock()
				select {
				case c.eventWakeCh <- struct{}{}:
				default:
				}
			}
		} else if c.xfixesFirstEvent != 0 && evType == c.xfixesFirstEvent+1 {
			// XFixesCursorNotify (firstEvent + 1)
			c.mu.Lock()
			c.cursorDirty = true
			c.mu.Unlock()
			select {
			case c.eventWakeCh <- struct{}{}:
			default:
			}
		}
	}
}

func (c *x11CaptureClient) WakeCh() <-chan struct{} {
	return c.eventWakeCh
}

func (c *x11CaptureClient) HasDamage() bool {
	return c.hasDamage
}

func (c *x11CaptureClient) Size() (int, int) {
	return c.info.rootWidth, c.info.rootHeight
}

// ResetDamage clears any accumulated server-side XDamage region immediately (e.g. right after
// grabbing the initial full frame) so subsequent sub-window draws always emit fresh DamageNotify events.
func (c *x11CaptureClient) ResetDamage() {
	c.mu.Lock()
	c.dirtyValid = false
	evConn := c.evConn
	hasDmg := c.hasDamage
	dmgOp := c.damageOpcode
	dmgXID := c.damageXID
	c.mu.Unlock()

	if hasDmg && evConn != nil {
		var sub [16]byte
		sub[0] = dmgOp
		sub[1] = 3 // DamageSubtract
		binary.LittleEndian.PutUint16(sub[2:4], 4)
		binary.LittleEndian.PutUint32(sub[4:8], dmgXID)
		_, _ = evConn.Write(sub[:])
	}
}

// ConsumeDirty returns the accumulated XDamage bounding box and re-arms DamageSubtract.
func (c *x11CaptureClient) ConsumeDirty() (x, y, w, h int, ok bool) {
	c.mu.Lock()
	if !c.dirtyValid {
		c.mu.Unlock()
		return 0, 0, 0, 0, false
	}
	x0, y0, x1, y1 := c.dirtyX0, c.dirtyY0, c.dirtyX1, c.dirtyY1
	c.dirtyValid = false
	evConn := c.evConn
	hasDmg := c.hasDamage
	dmgOp := c.damageOpcode
	dmgXID := c.damageXID
	c.mu.Unlock()

	if hasDmg && evConn != nil {
		var sub [16]byte
		sub[0] = dmgOp
		sub[1] = 3 // DamageSubtract
		binary.LittleEndian.PutUint16(sub[2:4], 4)
		binary.LittleEndian.PutUint32(sub[4:8], dmgXID)
		// repair=None (0), parts=None (0) -> clears entire damage region and re-arms notifications
		_, _ = evConn.Write(sub[:])
	}
	return x0, y0, x1 - x0, y1 - y0, true
}

func (c *x11CaptureClient) CursorDirty() bool {
	c.mu.Lock()
	v := c.cursorDirty
	c.mu.Unlock()
	return v
}

// GrabRect copies tile-aligned rectangle (rx, ry, rw, rh) from the X11 root window via Core X11 GetImage (ZPixmap)
// directly into c.fullFrameBuf and returns c.fullFrameBuf.
func (c *x11CaptureClient) GrabRect(rx, ry, rw, rh int) ([]byte, error) {
	W, H := c.info.rootWidth, c.info.rootHeight
	if rx < 0 {
		rw += rx
		rx = 0
	}
	if ry < 0 {
		rh += ry
		ry = 0
	}
	if rw <= 0 || rh <= 0 {
		return c.fullFrameBuf, nil
	}
	// Align grab bounds outward to 64x64 tile boundaries so every pixel of every inspected
	// QOI tile in c.fullFrameBuf is freshly read from X11.
	x0 := (rx / tileSize) * tileSize
	y0 := (ry / tileSize) * tileSize
	x1 := minInt(W, ((rx+rw+tileSize-1)/tileSize)*tileSize)
	y1 := minInt(H, ((ry+rh+tileSize-1)/tileSize)*tileSize)
	rx, ry, rw, rh = x0, y0, x1-x0, y1-y0
	if rw <= 0 || rh <= 0 {
		return c.fullFrameBuf, nil
	}

	var req [20]byte
	req[0] = 73 // Core X11 GetImage
	req[1] = 2  // ZPixmap
	binary.LittleEndian.PutUint16(req[2:4], 5)
	binary.LittleEndian.PutUint32(req[4:8], c.info.rootWindow)
	binary.LittleEndian.PutUint16(req[8:10], uint16(int16(rx)))
	binary.LittleEndian.PutUint16(req[10:12], uint16(int16(ry)))
	binary.LittleEndian.PutUint16(req[12:14], uint16(rw))
	binary.LittleEndian.PutUint16(req[14:16], uint16(rh))
	binary.LittleEndian.PutUint32(req[16:20], 0xFFFFFFFF)

	_ = c.reqConn.SetDeadline(time.Now().Add(3 * time.Second))
	defer func() { _ = c.reqConn.SetDeadline(time.Time{}) }()

	if _, err := c.reqConn.Write(req[:]); err != nil {
		return nil, err
	}

	hdr, err := x11ReadReply32(c.reqReader, "GetImage")
	if err != nil {
		return nil, err
	}

	bodyLen := int(binary.LittleEndian.Uint32(hdr[4:8])) * 4
	needBytes := rw * rh * 4
	if bodyLen < needBytes {
		return nil, fmt.Errorf("short X11 GetImage reply: got %d bytes, expected >= %d", bodyLen, needBytes)
	}

	if rx == 0 && ry == 0 && rw == W && rh == H && bodyLen == len(c.fullFrameBuf) {
		if _, err := io.ReadFull(c.reqReader, c.fullFrameBuf); err != nil {
			return nil, err
		}
		return c.fullFrameBuf, nil
	}

	if cap(c.scratchReplyBuf) < bodyLen {
		c.scratchReplyBuf = make([]byte, bodyLen)
	}
	tmp := c.scratchReplyBuf[:bodyLen]
	if _, err := io.ReadFull(c.reqReader, tmp); err != nil {
		return nil, err
	}

	dstStride := W * 4
	srcStride := rw * 4
	for y := 0; y < rh; y++ {
		dstOff := (ry+y)*dstStride + rx*4
		srcOff := y * srcStride
		copy(c.fullFrameBuf[dstOff:dstOff+srcStride], tmp[srcOff:srcOff+srcStride])
	}
	return c.fullFrameBuf, nil
}

// FetchCursorPNG queries XFixesGetCursorImage and returns a PNG cursor + hotspot when the cursor
// shape has changed (returns nil PNG if unchanged or unavailable).
func (c *x11CaptureClient) FetchCursorPNG(force bool) (pngBytes []byte, xhot, yhot uint16, err error) {
	if !c.hasXFixes {
		return nil, 0, 0, nil
	}
	c.mu.Lock()
	dirty := c.cursorDirty
	c.cursorDirty = false
	lastSer := c.lastCursorSer
	c.mu.Unlock()
	if !dirty && !force {
		return nil, 0, 0, nil
	}

	var req [4]byte
	req[0] = c.xfixesOpcode
	req[1] = 4 // XFixesGetCursorImage
	binary.LittleEndian.PutUint16(req[2:4], 1)

	_ = c.reqConn.SetDeadline(time.Now().Add(2 * time.Second))
	defer func() { _ = c.reqConn.SetDeadline(time.Time{}) }()

	if _, err := c.reqConn.Write(req[:]); err != nil {
		return nil, 0, 0, err
	}
	hdr, err := x11ReadReply32(c.reqReader, "XFixesGetCursorImage")
	if err != nil {
		return nil, 0, 0, err
	}

	bodyLen := int(binary.LittleEndian.Uint32(hdr[4:8])) * 4
	cw := int(binary.LittleEndian.Uint16(hdr[12:14]))
	ch := int(binary.LittleEndian.Uint16(hdr[14:16]))
	xhot = binary.LittleEndian.Uint16(hdr[16:18])
	yhot = binary.LittleEndian.Uint16(hdr[18:20])
	serial := binary.LittleEndian.Uint32(hdr[20:24])

	raw := make([]byte, bodyLen)
	if bodyLen > 0 {
		if _, err := io.ReadFull(c.reqReader, raw); err != nil {
			return nil, 0, 0, err
		}
	}
	if !force && serial == lastSer {
		return nil, 0, 0, nil
	}
	c.mu.Lock()
	c.lastCursorSer = serial
	c.mu.Unlock()

	if cw <= 0 || ch <= 0 || cw > 128 || ch > 128 || len(raw) < cw*ch*4 {
		return nil, 0, 0, nil
	}

	img := image.NewNRGBA(image.Rect(0, 0, cw, ch))
	for i := 0; i < cw*ch; i++ {
		px := binary.LittleEndian.Uint32(raw[i*4 : i*4+4])
		a := byte((px >> 24) & 0xFF)
		r := byte((px >> 16) & 0xFF)
		g := byte((px >> 8) & 0xFF)
		b := byte(px & 0xFF)
		// Un-premultiply ARGB -> straight NRGBA
		if a > 0 && a < 255 {
			r = byte(minInt(255, int(r)*255/int(a)))
			g = byte(minInt(255, int(g)*255/int(a)))
			b = byte(minInt(255, int(b)*255/int(a)))
		}
		d := i * 4
		img.Pix[d] = r
		img.Pix[d+1] = g
		img.Pix[d+2] = b
		img.Pix[d+3] = a
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, 0, 0, err
	}
	return buf.Bytes(), xhot, yhot, nil
}

func (c *x11CaptureClient) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	reqConn := c.reqConn
	evConn := c.evConn
	c.mu.Unlock()

	if reqConn != nil {
		_ = reqConn.Close()
	}
	if evConn != nil {
		_ = evConn.Close()
	}
}
