package remotedesktop

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
	"runtime"
	"sync"
)

const (
	tileSize         = 64
	tileCodecQOIRGB  = 1 // 100% bit-exact lossless 4:4:4 RGB (QOI stream, opaque alpha=255)
	tileCodecJPEG    = 2 // Fast lossy burst for noisy photo/video tiles (auto-refined to QOI 140ms after motion stops)
	maxStripTiles    = 4 // Coalesce up to 4 adjacent 64px tiles (256x64) per strip for optimal QOI RLE + parallelism
)

// encodeQOIRect encodes a sub-rectangle (rx, ry, rw, rh) from a 32-bit pixel framebuffer directly
// into a headerless opaque-RGB QOI stream (zero intermediate copy, ~400 MB/s per core).
// When isBGRX is true, source bytes are X11 ZPixmap little-endian [B, G, R, X]; otherwise [R, G, B, A].
func encodeQOIRect(dst []byte, pix []byte, stride, rx, ry, rw, rh int, isBGRX bool) []byte {
	need := rw*rh*4 + 16
	if cap(dst) < need {
		dst = make([]byte, 0, need)
	} else {
		dst = dst[:0]
	}

	var index [64][3]byte
	var pr, pg, pb byte
	run := 0

	for y := 0; y < rh; y++ {
		rowOff := (ry+y)*stride + rx*4
		for x := 0; x < rw; x++ {
			off := rowOff + x*4
			var r, g, b byte
			if isBGRX {
				b = pix[off]
				g = pix[off+1]
				r = pix[off+2]
			} else {
				r = pix[off]
				g = pix[off+1]
				b = pix[off+2]
			}

			if r == pr && g == pg && b == pb {
				run++
				if run == 62 {
					dst = append(dst, 0xC0|byte(run-1))
					run = 0
				}
				continue
			}

			if run > 0 {
				dst = append(dst, 0xC0|byte(run-1))
				run = 0
			}

			// Fast QOI hash for opaque alpha=255: (r*3 + g*5 + b*7 + 255*11) & 63 == (r*3 + g*5 + b*7 + 53) & 63
			idx := (int(r)*3 + int(g)*5 + int(b)*7 + 53) & 63
			if index[idx][0] == r && index[idx][1] == g && index[idx][2] == b {
				dst = append(dst, byte(idx))
			} else {
				index[idx][0] = r
				index[idx][1] = g
				index[idx][2] = b

				vr := int(int8(r - pr))
				vg := int(int8(g - pg))
				vb := int(int8(b - pb))

				if vr >= -2 && vr <= 1 && vg >= -2 && vg <= 1 && vb >= -2 && vb <= 1 {
					dst = append(dst, 0x40|byte((vr+2)<<4)|byte((vg+2)<<2)|byte(vb+2))
				} else {
					vgr := vr - vg
					vgb := vb - vg
					if vg >= -32 && vg <= 31 && vgr >= -8 && vgr <= 7 && vgb >= -8 && vgb <= 7 {
						dst = append(dst, 0x80|byte(vg+32), byte((vgr+8)<<4)|byte(vgb+8))
					} else {
						dst = append(dst, 0xFE, r, g, b)
					}
				}
			}

			pr, pg, pb = r, g, b
		}
	}

	if run > 0 {
		dst = append(dst, 0xC0|byte(run-1))
	}
	return dst
}

// decodeQOIRGB decodes a headerless opaque-RGB QOI stream into an RGBA pixel buffer (used in unit tests).
func decodeQOIRGB(src []byte, rw, rh int) []byte {
	total := rw * rh * 4
	out := make([]byte, total)
	var index [64][3]byte
	var pr, pg, pb byte
	pos := 0
	p := 0
	n := len(src)

	for p < total {
		if pos >= n {
			break
		}
		b1 := src[pos]
		pos++
		if b1 == 0xFE {
			if pos+3 > n {
				break
			}
			pr, pg, pb = src[pos], src[pos+1], src[pos+2]
			pos += 3
			idx := (int(pr)*3 + int(pg)*5 + int(pb)*7 + 53) & 63
			index[idx] = [3]byte{pr, pg, pb}
			out[p], out[p+1], out[p+2], out[p+3] = pr, pg, pb, 255
			p += 4
		} else {
			tag := b1 & 0xC0
			switch tag {
			case 0xC0: // RUN
				run := int(b1&0x3F) + 1
				for i := 0; i < run && p < total; i++ {
					out[p], out[p+1], out[p+2], out[p+3] = pr, pg, pb, 255
					p += 4
				}
			case 0x00: // INDEX
				c := index[b1]
				pr, pg, pb = c[0], c[1], c[2]
				out[p], out[p+1], out[p+2], out[p+3] = pr, pg, pb, 255
				p += 4
			case 0x40: // DIFF
				pr += byte(int((b1>>4)&3) - 2)
				pg += byte(int((b1>>2)&3) - 2)
				pb += byte(int(b1&3) - 2)
				idx := (int(pr)*3 + int(pg)*5 + int(pb)*7 + 53) & 63
				index[idx] = [3]byte{pr, pg, pb}
				out[p], out[p+1], out[p+2], out[p+3] = pr, pg, pb, 255
				p += 4
			case 0x80: // LUMA
				if pos >= n {
					break
				}
				b2 := src[pos]
				pos++
				vg := int(b1&0x3F) - 32
				pr += byte(vg + int((b2>>4)&0x0F) - 8)
				pg += byte(vg)
				pb += byte(vg + int(b2&0x0F) - 8)
				idx := (int(pr)*3 + int(pg)*5 + int(pb)*7 + 53) & 63
				index[idx] = [3]byte{pr, pg, pb}
				out[p], out[p+1], out[p+2], out[p+3] = pr, pg, pb, 255
				p += 4
			}
		}
	}
	return out
}

func encodeJPEGRect(pix []byte, stride, rx, ry, rw, rh int, isBGRX bool, quality int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, rw, rh))
	for y := 0; y < rh; y++ {
		srcOff := (ry+y)*stride + rx*4
		dstOff := y * img.Stride
		if !isBGRX {
			copy(img.Pix[dstOff:dstOff+rw*4], pix[srcOff:srcOff+rw*4])
		} else {
			for x := 0; x < rw; x++ {
				s := srcOff + x*4
				d := dstOff + x*4
				img.Pix[d] = pix[s+2]
				img.Pix[d+1] = pix[s+1]
				img.Pix[d+2] = pix[s]
				img.Pix[d+3] = 255
			}
		}
	}
	var buf bytes.Buffer
	buf.Grow(rw * rh / 4)
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality})
	return buf.Bytes()
}

type tileRect struct {
	x, y, w, h int
	tx0, tx1   int
	ty         int
}

type encodedTile struct {
	x, y, w, h uint16
	codec      byte
	data       []byte
}

// turboFrameEncoder performs fast 64x64 tile diffing, horizontal strip coalescing, parallel QOI-RGB
// lossless encoding, and automatic progressive JPEG->lossless refinement for noisy motion bursts.
type turboFrameEncoder struct {
	width       int
	height      int
	cols        int
	rows        int
	prevPix     []byte
	needsRefine []bool
	hasPrev     bool
}

func (e *turboFrameEncoder) reset(w, h int) {
	e.width = w
	e.height = h
	e.cols = (w + tileSize - 1) / tileSize
	e.rows = (h + tileSize - 1) / tileSize
	e.prevPix = make([]byte, w*h*4)
	e.needsRefine = make([]bool, e.cols*e.rows)
	e.hasPrev = false
}

func (e *turboFrameEncoder) tileChanged(cur []byte, stride, tx, ty int) bool {
	if !e.hasPrev {
		return true
	}
	rx := tx * tileSize
	ry := ty * tileSize
	rw := minInt(tileSize, e.width-rx)
	rh := minInt(tileSize, e.height-ry)
	rowBytes := rw * 4
	for y := 0; y < rh; y++ {
		off := (ry+y)*stride + rx*4
		if !bytes.Equal(cur[off:off+rowBytes], e.prevPix[off:off+rowBytes]) {
			return true
		}
	}
	return false
}

func (e *turboFrameEncoder) copyTileToPrev(cur []byte, stride, tx, ty int) {
	rx := tx * tileSize
	ry := ty * tileSize
	rw := minInt(tileSize, e.width-rx)
	rh := minInt(tileSize, e.height-ry)
	rowBytes := rw * 4
	for y := 0; y < rh; y++ {
		off := (ry+y)*stride + rx*4
		copy(e.prevPix[off:off+rowBytes], cur[off:off+rowBytes])
	}
}

// EncodeDiff compares curPix against prevPix inside dirtyRect (or the whole frame when fullFrame=true),
// encodes changed regions in parallel, and builds a ready-to-send binary frame packet (type 0x01).
// Returns (packet, dirtyTileCount, hadLossyTiles).
func (e *turboFrameEncoder) EncodeDiff(
	curPix []byte,
	w, h int,
	isBGRX bool,
	dirtyX, dirtyY, dirtyW, dirtyH int,
	forceFull bool,
	forceLossless bool,
	frameSeq uint32,
	serverSendMs uint64,
) (pkt []byte, changedTiles int, hadLossy bool) {
	if w <= 0 || h <= 0 || len(curPix) < w*h*4 {
		return nil, 0, false
	}
	if e.width != w || e.height != h || len(e.prevPix) != w*h*4 {
		e.reset(w, h)
		forceFull = true
	}

	stride := w * 4
	minTX, minTY := 0, 0
	maxTX, maxTY := e.cols-1, e.rows-1
	if !forceFull && e.hasPrev && dirtyW > 0 && dirtyH > 0 {
		minTX = maxInt(0, dirtyX/tileSize)
		minTY = maxInt(0, dirtyY/tileSize)
		maxTX = minInt(e.cols-1, (dirtyX+dirtyW-1)/tileSize)
		maxTY = minInt(e.rows-1, (dirtyY+dirtyH-1)/tileSize)
	}

	// Pass 1: find dirty tiles and coalesce adjacent dirty tiles horizontally into strips
	var strips []tileRect
	for ty := minTY; ty <= maxTY; ty++ {
		tx := minTX
		for tx <= maxTX {
			idx := ty*e.cols + tx
			dirty := forceFull || (forceLossless && e.needsRefine[idx]) || e.tileChanged(curPix, stride, tx, ty)
			if !dirty {
				tx++
				continue
			}
			tx0 := tx
			tx1 := tx
			for tx1+1 <= maxTX && (tx1-tx0+1) < maxStripTiles {
				nIdx := ty*e.cols + (tx1 + 1)
				if forceFull || (forceLossless && e.needsRefine[nIdx]) || e.tileChanged(curPix, stride, tx1+1, ty) {
					tx1++
				} else {
					break
				}
			}
			rx := tx0 * tileSize
			ry := ty * tileSize
			rw := minInt((tx1-tx0+1)*tileSize, w-rx)
			rh := minInt(tileSize, h-ry)
			strips = append(strips, tileRect{x: rx, y: ry, w: rw, h: rh, tx0: tx0, tx1: tx1, ty: ty})
			for k := tx0; k <= tx1; k++ {
				e.copyTileToPrev(curPix, stride, k, ty)
				changedTiles++
			}
			tx = tx1 + 1
		}
	}
	e.hasPrev = true

	if len(strips) == 0 {
		return nil, 0, false
	}

	totalTiles := e.cols * e.rows
	isMotionBurst := !forceLossless && changedTiles*100 >= totalTiles*35

	// Pass 2: parallel tile encoding across CPU cores
	results := make([]encodedTile, len(strips))
	lossyFlags := make([]bool, len(strips))

	workers := runtime.NumCPU()
	if workers > 8 {
		workers = 8
	}
	if workers < 1 {
		workers = 1
	}
	if len(strips) < workers {
		workers = len(strips)
	}

	if workers == 1 {
		var scratch []byte
		for i, st := range strips {
			scratch = encodeQOIRect(scratch, curPix, stride, st.x, st.y, st.w, st.h, isBGRX)
			codec := byte(tileCodecQOIRGB)
			data := append([]byte(nil), scratch...)
			if isMotionBurst && len(data) > (st.w*st.h*4)/4 {
				jpg := encodeJPEGRect(curPix, stride, st.x, st.y, st.w, st.h, isBGRX, 82)
				if len(jpg) > 0 && len(jpg)*2 < len(data) {
					codec = tileCodecJPEG
					data = jpg
					lossyFlags[i] = true
				}
			}
			results[i] = encodedTile{
				x: uint16(st.x), y: uint16(st.y), w: uint16(st.w), h: uint16(st.h),
				codec: codec, data: data,
			}
		}
	} else {
		var wg sync.WaitGroup
		ch := make(chan int, len(strips))
		for i := range strips {
			ch <- i
		}
		close(ch)
		for wIdx := 0; wIdx < workers; wIdx++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				var scratch []byte
				for i := range ch {
					st := strips[i]
					scratch = encodeQOIRect(scratch, curPix, stride, st.x, st.y, st.w, st.h, isBGRX)
					codec := byte(tileCodecQOIRGB)
					data := append([]byte(nil), scratch...)
					if isMotionBurst && len(data) > (st.w*st.h*4)/4 {
						jpg := encodeJPEGRect(curPix, stride, st.x, st.y, st.w, st.h, isBGRX, 82)
						if len(jpg) > 0 && len(jpg)*2 < len(data) {
							codec = tileCodecJPEG
							data = jpg
							lossyFlags[i] = true
						}
					}
					results[i] = encodedTile{
						x: uint16(st.x), y: uint16(st.y), w: uint16(st.w), h: uint16(st.h),
						codec: codec, data: data,
					}
				}
			}()
		}
		wg.Wait()
	}

	// Update needsRefine bitmap & calculate total packet size
	totalBytes := 20 // 20-byte frame header
	for i, st := range strips {
		if lossyFlags[i] {
			hadLossy = true
			for k := st.tx0; k <= st.tx1; k++ {
				e.needsRefine[st.ty*e.cols+k] = true
			}
		} else {
			for k := st.tx0; k <= st.tx1; k++ {
				e.needsRefine[st.ty*e.cols+k] = false
			}
		}
		totalBytes += 14 + len(results[i].data)
	}

	// Serialize binary frame packet:
	// [0]     = 0x01 (frame batch)
	// [1]     = flags (bit0=fullFrame, bit1=hasLossy)
	// [2:4]   = width (uint16 LE)
	// [4:6]   = height (uint16 LE)
	// [6:10]  = frameSeq (uint32 LE)
	// [10:18] = serverSendMs (uint64 LE)
	// [18:20] = tileCount (uint16 LE)
	// Each tile (14-byte header + data):
	//   [0:2] x, [2:4] y, [4:6] w, [6:8] h, [8] codec, [9] reserved, [10:14] dataLen (uint32 LE)
	pkt = make([]byte, totalBytes)
	pkt[0] = 0x01
	var flags byte
	if forceFull {
		flags |= 1
	}
	if hadLossy {
		flags |= 2
	}
	pkt[1] = flags
	binary.LittleEndian.PutUint16(pkt[2:4], uint16(w))
	binary.LittleEndian.PutUint16(pkt[4:6], uint16(h))
	binary.LittleEndian.PutUint32(pkt[6:10], frameSeq)
	binary.LittleEndian.PutUint64(pkt[10:18], serverSendMs)
	binary.LittleEndian.PutUint16(pkt[18:20], uint16(len(results)))

	off := 20
	for _, r := range results {
		binary.LittleEndian.PutUint16(pkt[off:off+2], r.x)
		binary.LittleEndian.PutUint16(pkt[off+2:off+4], r.y)
		binary.LittleEndian.PutUint16(pkt[off+4:off+6], r.w)
		binary.LittleEndian.PutUint16(pkt[off+6:off+8], r.h)
		pkt[off+8] = r.codec
		pkt[off+9] = 0
		binary.LittleEndian.PutUint32(pkt[off+10:off+14], uint32(len(r.data)))
		off += 14
		copy(pkt[off:off+len(r.data)], r.data)
		off += len(r.data)
	}
	return pkt, changedTiles, hadLossy
}

func (e *turboFrameEncoder) HasPendingRefinement() bool {
	for _, v := range e.needsRefine {
		if v {
			return true
		}
	}
	return false
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
