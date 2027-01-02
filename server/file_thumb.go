package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
)

const (
	maxThumbInputBytes   = 20 * 1024 * 1024 // 20 MiB hard cap before thumbnail decode
	maxThumbSourcePixels = 36_000_000       // 36 MP pixel-bomb guard
	maxThumbSourceDim    = 12000            // 12000 px max width/height guard
	maxExifHeaderBytes   = 64 * 1024        // 64 KiB APP1/EXIF sniff budget
	thumbJPEGQuality     = 82
)

// thumbDecodeSem bounds concurrent in-memory image decoding/resizing to prevent OOM spikes.
var thumbDecodeSem = make(chan struct{}, 2)

// parseAllowedThumbSize validates the strict ?thumb= allowlist (144 | 360 | 480).
func parseAllowedThumbSize(raw string) (int, bool) {
	switch strings.TrimSpace(raw) {
	case "144":
		return 144, true
	case "360":
		return 360, true
	case "480":
		return 480, true
	default:
		return 0, false
	}
}

// isThumbEligibleExt reports whether ext is in the zero-dependency thumbnail allowlist (.jpg/.jpeg/.png).
func isThumbEligibleExt(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".jpg", ".jpeg", ".png":
		return true
	default:
		return false
	}
}

// isThumbEligible checks format allowlist and size budget before computing t1 ETag or decoding.
func isThumbEligible(ext string, size int64) bool {
	return isThumbEligibleExt(ext) && size > 0 && size <= maxThumbInputBytes
}

func computeFileStatFingerprint(fstat os.FileInfo) string {
	raw := strconv.FormatInt(fstat.Size(), 10) + ":" + strconv.FormatInt(fstat.ModTime().UnixNano(), 10)
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:8])
}

// computeOriginalFileETag builds a double-quoted strong ETag from post-open fstat without leaking paths/inodes.
func computeOriginalFileETag(fstat os.FileInfo) string {
	return fmt.Sprintf(`"v1-%s"`, computeFileStatFingerprint(fstat))
}

// computeThumbFileETag builds a double-quoted variant ETag for ?thumb=144|360|480.
func computeThumbFileETag(thumbPx int, fstat os.FileInfo) string {
	return fmt.Sprintf(`"t1-%d-%s"`, thumbPx, computeFileStatFingerprint(fstat))
}

// matchIfNoneMatch performs RFC 7232 weak ETag comparison supporting "*", W/ prefixes, and comma-separated lists.
func matchIfNoneMatch(headerVal, etag string) bool {
	etag = strings.TrimSpace(etag)
	if headerVal == "" || etag == "" {
		return false
	}
	target := stripWeakETag(etag)
	if len(target) < 2 || target[0] != '"' || target[len(target)-1] != '"' {
		return false
	}
	for _, rawPart := range strings.Split(headerVal, ",") {
		cand := strings.TrimSpace(rawPart)
		if cand == "" {
			continue
		}
		if cand == "*" {
			return true
		}
		if stripWeakETag(cand) == target {
			return true
		}
	}
	return false
}

// matchIfNoneMatchValues checks all If-None-Match header lines on a request.
func matchIfNoneMatchValues(vals []string, etag string) bool {
	for _, v := range vals {
		if matchIfNoneMatch(v, etag) {
			return true
		}
	}
	return false
}

// readJPEGExifOrientation reads up to 64 KiB from f and extracts TIFF EXIF Orientation tag 0x0112 (1..8).
// Returns 1 on any non-JPEG, missing EXIF, or malformed segment, and always seeks f back to offset 0.
func readJPEGExifOrientation(f *os.File) int {
	if f == nil {
		return 1
	}
	defer func() { _, _ = f.Seek(0, io.SeekStart) }()
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 1
	}
	buf := make([]byte, maxExifHeaderBytes)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return 1
	}
	return parseJPEGExifOrientation(buf[:n])
}

func parseJPEGExifOrientation(buf []byte) int {
	if len(buf) < 4 || buf[0] != 0xFF || buf[1] != 0xD8 {
		return 1
	}
	pos := 2
	for pos < len(buf) {
		if buf[pos] != 0xFF {
			return 1
		}
		for pos < len(buf) && buf[pos] == 0xFF {
			pos++
		}
		if pos >= len(buf) {
			return 1
		}
		marker := buf[pos]
		pos++
		// EOI, SOS, or stuffed zero byte terminate metadata header scanning.
		if marker == 0xD9 || marker == 0xDA || marker == 0x00 {
			return 1
		}
		// Standalone markers without length payload (RST0..RST7, SOI, TEM).
		if (marker >= 0xD0 && marker <= 0xD8) || marker == 0x01 {
			continue
		}
		if pos+2 > len(buf) {
			return 1
		}
		segLen := int(binary.BigEndian.Uint16(buf[pos : pos+2]))
		if segLen < 2 || pos+segLen > len(buf) {
			return 1
		}
		if marker == 0xE1 { // APP1
			seg := buf[pos+2 : pos+segLen]
			if orient, ok := parseExifAPP1Orientation(seg); ok {
				return orient
			}
		}
		pos += segLen
	}
	return 1
}

func parseExifAPP1Orientation(seg []byte) (int, bool) {
	if len(seg) < 14 || !bytes.HasPrefix(seg, []byte("Exif\x00\x00")) {
		return 1, false
	}
	tiff := seg[6:]
	var bo binary.ByteOrder
	switch {
	case tiff[0] == 'I' && tiff[1] == 'I':
		bo = binary.LittleEndian
	case tiff[0] == 'M' && tiff[1] == 'M':
		bo = binary.BigEndian
	default:
		return 1, false
	}
	if bo.Uint16(tiff[2:4]) != 0x002A {
		return 1, false
	}
	ifdOff := uint64(bo.Uint32(tiff[4:8]))
	if ifdOff+2 > uint64(len(tiff)) {
		return 1, false
	}
	numEntries := int(bo.Uint16(tiff[ifdOff : ifdOff+2]))
	if numEntries > 256 {
		numEntries = 256
	}
	for i := 0; i < numEntries; i++ {
		off := ifdOff + 2 + uint64(i)*12
		if off+12 > uint64(len(tiff)) {
			break
		}
		tag := bo.Uint16(tiff[off : off+2])
		if tag != 0x0112 {
			continue
		}
		typ := bo.Uint16(tiff[off+2 : off+4])
		count := bo.Uint32(tiff[off+4 : off+8])
		if typ == 3 && count == 1 { // TIFF SHORT
			val := int(bo.Uint16(tiff[off+8 : off+10]))
			if val >= 1 && val <= 8 {
				return val, true
			}
		}
		return 1, false
	}
	return 1, false
}

// buildSafeThumbnail decodes, EXIF-orients, area-downscales, and encodes a JPEG/PNG thumbnail
// strictly in memory. On any unsupported format, pixel-bomb rejection, or decode failure, it
// rewinds f to offset 0 and returns a non-nil error so the caller smoothly falls back to the original file.
func buildSafeThumbnail(ctx context.Context, f *os.File, maxSide int) ([]byte, string, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case thumbDecodeSem <- struct{}{}:
		defer func() { <-thumbDecodeSem }()
	case <-ctx.Done():
		return nil, "", true, ctx.Err()
	}
	if ctx.Err() != nil {
		return nil, "", true, ctx.Err()
	}

	orientation := readJPEGExifOrientation(f)

	cfg, format, err := image.DecodeConfig(f)
	_, _ = f.Seek(0, io.SeekStart)
	if err != nil {
		return nil, "", false, err
	}
	if format != "jpeg" && format != "png" {
		return nil, "", false, fmt.Errorf("unsupported thumbnail format: %s", format)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 ||
		cfg.Width > maxThumbSourceDim || cfg.Height > maxThumbSourceDim ||
		int64(cfg.Width)*int64(cfg.Height) > maxThumbSourcePixels {
		return nil, "", false, fmt.Errorf("image dimensions %dx%d exceed thumbnail limits", cfg.Width, cfg.Height)
	}
	if format != "jpeg" {
		orientation = 1
	}

	img, decFormat, err := image.Decode(f)
	_, _ = f.Seek(0, io.SeekStart)
	if err != nil {
		return nil, "", false, err
	}
	if decFormat != "jpeg" && decFormat != "png" {
		return nil, "", false, fmt.Errorf("unsupported decoded format: %s", decFormat)
	}

	b := img.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	if srcW <= 0 || srcH <= 0 {
		return nil, "", false, errors.New("empty image bounds")
	}

	dstW, dstH := fitThumbDimensions(srcW, srcH, maxSide)
	scaled := areaResizeToNRGBA(img, dstW, dstH)
	if orientation >= 2 && orientation <= 8 {
		scaled = applyExifOrientationNRGBA(scaled, orientation)
	}

	var out bytes.Buffer
	if nrgbaHasTransparency(scaled) {
		if err := png.Encode(&out, scaled); err != nil {
			return nil, "", false, err
		}
		return out.Bytes(), "image/png", false, nil
	}
	if err := jpeg.Encode(&out, scaled, &jpeg.Options{Quality: thumbJPEGQuality}); err != nil {
		return nil, "", false, err
	}
	return out.Bytes(), "image/jpeg", false, nil
}

func fitThumbDimensions(srcW, srcH, maxSide int) (int, int) {
	if srcW <= 0 || srcH <= 0 || maxSide <= 0 {
		return 1, 1
	}
	if srcW <= maxSide && srcH <= maxSide {
		return srcW, srcH
	}
	if srcW >= srcH {
		dstW := maxSide
		dstH := int(math.Round(float64(srcH) * float64(maxSide) / float64(srcW)))
		if dstH < 1 {
			dstH = 1
		}
		return dstW, dstH
	}
	dstH := maxSide
	dstW := int(math.Round(float64(srcW) * float64(maxSide) / float64(srcH)))
	if dstW < 1 {
		dstW = 1
	}
	return dstW, dstH
}

func clampUint8(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v)
}

// readPremulRGBA returns alpha-premultiplied RGBA channels in [0..255] without interface boxing
// for common JPEG/PNG decoded image types.
func readPremulRGBA(src image.Image, x, y int) (r, g, b, a float64) {
	switch s := src.(type) {
	case *image.YCbCr:
		yi := s.YOffset(x, y)
		ci := s.COffset(x, y)
		rr, gg, bb := color.YCbCrToRGB(s.Y[yi], s.Cb[ci], s.Cr[ci])
		return float64(rr), float64(gg), float64(bb), 255
	case *image.NRGBA:
		off := s.PixOffset(x, y)
		aa := s.Pix[off+3]
		if aa == 255 {
			return float64(s.Pix[off]), float64(s.Pix[off+1]), float64(s.Pix[off+2]), 255
		}
		if aa == 0 {
			return 0, 0, 0, 0
		}
		af := float64(aa) / 255.0
		return float64(s.Pix[off]) * af, float64(s.Pix[off+1]) * af, float64(s.Pix[off+2]) * af, float64(aa)
	case *image.RGBA:
		off := s.PixOffset(x, y)
		return float64(s.Pix[off]), float64(s.Pix[off+1]), float64(s.Pix[off+2]), float64(s.Pix[off+3])
	case *image.Gray:
		v := float64(s.GrayAt(x, y).Y)
		return v, v, v, 255
	default:
		r16, g16, b16, a16 := src.At(x, y).RGBA()
		return float64(r16) / 257.0, float64(g16) / 257.0, float64(b16) / 257.0, float64(a16) / 257.0
	}
}

// areaResizeToNRGBA performs single-pass premultiplied box/area averaging (with exact fractional
// overlap weights) directly into a compact dstW x dstH *image.NRGBA without intermediate buffers.
func areaResizeToNRGBA(src image.Image, dstW, dstH int) *image.NRGBA {
	b := src.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	if dstW < 1 {
		dstW = 1
	}
	if dstH < 1 {
		dstH = 1
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	if srcW <= 0 || srcH <= 0 {
		return dst
	}

	if dstW == srcW && dstH == srcH {
		for y := 0; y < dstH; y++ {
			rowOff := y * dst.Stride
			for x := 0; x < dstW; x++ {
				pr, pg, pb, pa := readPremulRGBA(src, b.Min.X+x, b.Min.Y+y)
				off := rowOff + x*4
				outA := clampUint8(math.Round(pa))
				dst.Pix[off+3] = outA
				if pa > 1e-6 {
					inv := 255.0 / pa
					dst.Pix[off] = clampUint8(math.Round(pr * inv))
					dst.Pix[off+1] = clampUint8(math.Round(pg * inv))
					dst.Pix[off+2] = clampUint8(math.Round(pb * inv))
				}
			}
		}
		return dst
	}

	scaleX := float64(srcW) / float64(dstW)
	scaleY := float64(srcH) / float64(dstH)

	for dy := 0; dy < dstH; dy++ {
		sy0 := float64(dy) * scaleY
		sy1 := float64(dy+1) * scaleY
		iy0 := int(math.Floor(sy0))
		iy1 := int(math.Ceil(sy1))
		if iy0 < 0 {
			iy0 = 0
		}
		if iy1 > srcH {
			iy1 = srcH
		}
		rowOff := dy * dst.Stride

		for dx := 0; dx < dstW; dx++ {
			sx0 := float64(dx) * scaleX
			sx1 := float64(dx+1) * scaleX
			ix0 := int(math.Floor(sx0))
			ix1 := int(math.Ceil(sx1))
			if ix0 < 0 {
				ix0 = 0
			}
			if ix1 > srcW {
				ix1 = srcW
			}

			var sumR, sumG, sumB, sumA, sumW float64
			for iy := iy0; iy < iy1; iy++ {
				wy := math.Min(sy1, float64(iy+1)) - math.Max(sy0, float64(iy))
				if wy <= 0 {
					continue
				}
				sy := b.Min.Y + iy
				for ix := ix0; ix < ix1; ix++ {
					wx := math.Min(sx1, float64(ix+1)) - math.Max(sx0, float64(ix))
					if wx <= 0 {
						continue
					}
					w := wx * wy
					pr, pg, pb, pa := readPremulRGBA(src, b.Min.X+ix, sy)
					sumR += pr * w
					sumG += pg * w
					sumB += pb * w
					sumA += pa * w
					sumW += w
				}
			}

			off := rowOff + dx*4
			if sumW <= 0 {
				continue
			}
			outA := clampUint8(math.Round(sumA / sumW))
			dst.Pix[off+3] = outA
			if sumA > 1e-6 {
				denom := sumA / 255.0
				dst.Pix[off] = clampUint8(math.Round(sumR / denom))
				dst.Pix[off+1] = clampUint8(math.Round(sumG / denom))
				dst.Pix[off+2] = clampUint8(math.Round(sumB / denom))
			}
		}
	}
	return dst
}

// applyExifOrientationNRGBA transforms an NRGBA image according to EXIF Orientation values 1..8.
func applyExifOrientationNRGBA(src *image.NRGBA, orientation int) *image.NRGBA {
	if src == nil || orientation <= 1 || orientation > 8 {
		return src
	}
	w := src.Bounds().Dx()
	h := src.Bounds().Dy()
	dstW, dstH := w, h
	if orientation >= 5 {
		dstW, dstH = h, w
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	for dy := 0; dy < dstH; dy++ {
		dstRow := dy * dst.Stride
		for dx := 0; dx < dstW; dx++ {
			var sx, sy int
			switch orientation {
			case 2: // Flip horizontal
				sx, sy = w-1-dx, dy
			case 3: // Rotate 180
				sx, sy = w-1-dx, h-1-dy
			case 4: // Flip vertical
				sx, sy = dx, h-1-dy
			case 5: // Transpose
				sx, sy = dy, dx
			case 6: // Rotate 90 CW
				sx, sy = dy, h-1-dx
			case 7: // Transverse
				sx, sy = w-1-dy, h-1-dx
			case 8: // Rotate 270 CW (90 CCW)
				sx, sy = w-1-dy, dx
			default:
				sx, sy = dx, dy
			}
			sOff := sy*src.Stride + sx*4
			dOff := dstRow + dx*4
			copy(dst.Pix[dOff:dOff+4], src.Pix[sOff:sOff+4])
		}
	}
	return dst
}

func nrgbaHasTransparency(img *image.NRGBA) bool {
	if img == nil {
		return false
	}
	w := img.Bounds().Dx()
	h := img.Bounds().Dy()
	for y := 0; y < h; y++ {
		row := y * img.Stride
		for x := 0; x < w; x++ {
			if img.Pix[row+x*4+3] < 255 {
				return true
			}
		}
	}
	return false
}
