package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func setupFileThumbTestEnv(t *testing.T) (*http.ServeMux, *agyManager, string) {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", "")
	t.Setenv("WT_MIRROR_STATE_DIR", "")
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("HOME", tmp)

	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(t.Context(), mux, func(http.ResponseWriter, *http.Request) bool { return true }, func(uint32) string { return "" })
	return mux, mgr, tmp
}

func makeCornerMarkerImage(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	halfW, halfH := w/2, h/2
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var c color.NRGBA
			switch {
			case x < halfW && y < halfH:
				c = color.NRGBA{R: 240, G: 20, B: 20, A: 255} // Top-Left: Red
			case x >= halfW && y < halfH:
				c = color.NRGBA{R: 20, G: 230, B: 20, A: 255} // Top-Right: Green
			case x < halfW && y >= halfH:
				c = color.NRGBA{R: 20, G: 20, B: 240, A: 255} // Bottom-Left: Blue
			default:
				c = color.NRGBA{R: 240, G: 230, B: 20, A: 255} // Bottom-Right: Yellow
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

func buildJPEGWithExifOrientation(t *testing.T, img image.Image, orientation uint16, bo binary.ByteOrder) []byte {
	t.Helper()
	var raw bytes.Buffer
	if err := jpeg.Encode(&raw, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatalf("jpeg encode: %v", err)
	}
	jpgBytes := raw.Bytes()
	if len(jpgBytes) < 2 || jpgBytes[0] != 0xFF || jpgBytes[1] != 0xD8 {
		t.Fatal("missing JPEG SOI")
	}

	// Build minimal valid TIFF IFD0 with tag 0x0112 (Orientation, SHORT, count=1).
	var tiff bytes.Buffer
	if bo == binary.LittleEndian {
		tiff.WriteString("II")
	} else {
		tiff.WriteString("MM")
	}
	_ = binary.Write(&tiff, bo, uint16(0x002A))
	_ = binary.Write(&tiff, bo, uint32(8))   // IFD0 offset
	_ = binary.Write(&tiff, bo, uint16(1))   // 1 entry
	_ = binary.Write(&tiff, bo, uint16(0x0112))
	_ = binary.Write(&tiff, bo, uint16(3)) // SHORT
	_ = binary.Write(&tiff, bo, uint32(1)) // count
	_ = binary.Write(&tiff, bo, orientation)
	_ = binary.Write(&tiff, bo, uint16(0)) // pad
	_ = binary.Write(&tiff, bo, uint32(0)) // next IFD offset

	payload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	segLen := uint16(len(payload) + 2)
	var out bytes.Buffer
	out.Write([]byte{0xFF, 0xD8, 0xFF, 0xE1})
	_ = binary.Write(&out, binary.BigEndian, segLen)
	out.Write(payload)
	out.Write(jpgBytes[2:])
	return out.Bytes()
}

func buildMinimalPNGHeaderOnly(width, height uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'})
	var ihdr bytes.Buffer
	ihdr.WriteString("IHDR")
	_ = binary.Write(&ihdr, binary.BigEndian, width)
	_ = binary.Write(&ihdr, binary.BigEndian, height)
	ihdr.Write([]byte{8, 2, 0, 0, 0}) // 8-bit RGB
	_ = binary.Write(&buf, binary.BigEndian, uint32(13))
	buf.Write(ihdr.Bytes())
	_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(ihdr.Bytes()))
	// Empty IEND chunk (valid enough for image.DecodeConfig).
	_ = binary.Write(&buf, binary.BigEndian, uint32(0))
	buf.WriteString("IEND")
	_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE([]byte("IEND")))
	return buf.Bytes()
}

func TestFileThumbOriginalETag304AndMtimeMs(t *testing.T) {
	mux, _, tmp := setupFileThumbTestEnv(t)
	workDir := filepath.Join(tmp, "work")
	if err := os.MkdirAll(workDir, 0700); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(workDir, "notes.txt")
	if err := os.WriteFile(filePath, []byte("hello-v1"), 0600); err != nil {
		t.Fatal(err)
	}
	t1 := time.Date(2026, 3, 1, 10, 0, 0, 123000000, time.UTC)
	if err := os.Chtimes(filePath, t1, t1); err != nil {
		t.Fatal(err)
	}
	st1, err := os.Stat(filePath)
	if err != nil {
		t.Fatal(err)
	}

	reqURL := "/api/agy/file?path=" + url.QueryEscape(filePath)
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, reqURL, nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec1.Code, rec1.Body.String())
	}
	if cc := rec1.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("Cache-Control = %q, want 'private, no-store'", cc)
	}
	etag1 := rec1.Header().Get("ETag")
	if !strings.HasPrefix(etag1, `"v1-`) || !strings.HasSuffix(etag1, `"`) {
		t.Fatalf("unexpected quoted v1 ETag: %q", etag1)
	}
	if got := rec1.Header().Get("X-File-Mtime-Ms"); got != strconv.FormatInt(st1.ModTime().UnixMilli(), 10) {
		t.Fatalf("X-File-Mtime-Ms = %q, want %d", got, st1.ModTime().UnixMilli())
	}
	if rec1.Header().Get("X-iFlyTerm-Thumb") != "" {
		t.Fatalf("original file must NOT set X-iFlyTerm-Thumb, got %q", rec1.Header().Get("X-iFlyTerm-Thumb"))
	}

	// Conditional 304 checks: exact match, weak ETag, comma list, and wildcard.
	for _, inm := range []string{etag1, "W/" + etag1, `"other", ` + etag1, "*"} {
		req304 := httptest.NewRequest(http.MethodGet, reqURL, nil)
		req304.Header.Set("If-None-Match", inm)
		rec304 := httptest.NewRecorder()
		mux.ServeHTTP(rec304, req304)
		if rec304.Code != http.StatusNotModified {
			t.Fatalf("If-None-Match=%q: expected 304, got %d", inm, rec304.Code)
		}
		if rec304.Body.Len() != 0 {
			t.Fatalf("304 must have empty body, got %d bytes", rec304.Body.Len())
		}
		if rec304.Header().Get("ETag") != etag1 {
			t.Fatalf("304 missing ETag: got %q want %q", rec304.Header().Get("ETag"), etag1)
		}
		if rec304.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("304 missing Cache-Control: %q", rec304.Header().Get("Cache-Control"))
		}
		if rec304.Header().Get("X-File-Mtime-Ms") != strconv.FormatInt(st1.ModTime().UnixMilli(), 10) {
			t.Fatalf("304 missing X-File-Mtime-Ms: %q", rec304.Header().Get("X-File-Mtime-Ms"))
		}
	}

	// Mutate content length + advance mtime -> ETag changes and stale If-None-Match returns 200.
	if err := os.WriteFile(filePath, []byte("hello-v2-updated-content"), 0600); err != nil {
		t.Fatal(err)
	}
	t2 := t1.Add(5 * time.Second)
	if err := os.Chtimes(filePath, t2, t2); err != nil {
		t.Fatal(err)
	}
	req2 := httptest.NewRequest(http.MethodGet, reqURL, nil)
	req2.Header.Set("If-None-Match", etag1)
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 after file change, got %d", rec2.Code)
	}
	etag2 := rec2.Header().Get("ETag")
	if etag2 == etag1 || !strings.HasPrefix(etag2, `"v1-`) {
		t.Fatalf("expected new v1 ETag after update, old=%q new=%q", etag1, etag2)
	}
	if rec2.Body.String() != "hello-v2-updated-content" {
		t.Fatalf("unexpected body: %q", rec2.Body.String())
	}
}

func TestFileThumbSecurityAllowlistAndFallback(t *testing.T) {
	mux, _, tmp := setupFileThumbTestEnv(t)
	workDir := filepath.Join(tmp, "work")
	if err := os.MkdirAll(workDir, 0700); err != nil {
		t.Fatal(err)
	}

	// Create a valid PNG for allowlist tests.
	validPNG := filepath.Join(workDir, "ok.png")
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, makeCornerMarkerImage(200, 100)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(validPNG, pngBuf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}

	// 1. Invalid ?thumb= values MUST return 400 Bad Request.
	for _, bad := range []string{"0", "72", "200", "9999", "-1", "abc"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/agy/file?path="+url.QueryEscape(validPNG)+"&thumb="+bad, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("thumb=%q: expected 400, got %d", bad, rec.Code)
		}
		if rec.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("400 missing Cache-Control: %q", rec.Header().Get("Cache-Control"))
		}
	}

	// 2. Sensitive path (.env) with valid thumb MUST return 403 Forbidden.
	envFile := filepath.Join(workDir, ".env")
	if err := os.WriteFile(envFile, []byte("SECRET_KEY=topsecret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	recEnv := httptest.NewRecorder()
	mux.ServeHTTP(recEnv, httptest.NewRequest(http.MethodGet, "/api/agy/file?path="+url.QueryEscape(envFile)+"&thumb=144", nil))
	if recEnv.Code != http.StatusForbidden {
		t.Fatalf("sensitive .env with thumb=144 must return 403, got %d", recEnv.Code)
	}

	// 3. Non-jpg/png (.webp) with ?thumb=360 MUST smoothly fall back to original v1 ETag & NO X-iFlyTerm-Thumb.
	webpFile := filepath.Join(workDir, "sample.webp")
	webpRaw := []byte("RIFF\x10\x00\x00\x00WEBPVP8 fake-webp-payload")
	if err := os.WriteFile(webpFile, webpRaw, 0600); err != nil {
		t.Fatal(err)
	}
	recWebp := httptest.NewRecorder()
	mux.ServeHTTP(recWebp, httptest.NewRequest(http.MethodGet, "/api/agy/file?path="+url.QueryEscape(webpFile)+"&thumb=360", nil))
	if recWebp.Code != http.StatusOK {
		t.Fatalf("webp fallback expected 200, got %d", recWebp.Code)
	}
	if !strings.HasPrefix(recWebp.Header().Get("ETag"), `"v1-`) {
		t.Fatalf("webp fallback must use v1 ETag, got %q", recWebp.Header().Get("ETag"))
	}
	if recWebp.Header().Get("X-iFlyTerm-Thumb") != "" {
		t.Fatalf("webp fallback must NOT set X-iFlyTerm-Thumb, got %q", recWebp.Header().Get("X-iFlyTerm-Thumb"))
	}
	if !bytes.Equal(recWebp.Body.Bytes(), webpRaw) {
		t.Fatal("webp fallback body did not match original bytes")
	}

	// 4. Oversized (> 20 MiB) .jpg MUST fail eligibility BEFORE computing t1 ETag -> returns v1 ETag & no thumb header.
	bigJPG := filepath.Join(workDir, "huge.jpg")
	fBig, err := os.Create(bigJPG)
	if err != nil {
		t.Fatal(err)
	}
	if err := fBig.Truncate(maxThumbInputBytes + 1024); err != nil {
		_ = fBig.Close()
		t.Fatal(err)
	}
	_ = fBig.Close()
	recBig := httptest.NewRecorder()
	mux.ServeHTTP(recBig, httptest.NewRequest(http.MethodHead, "/api/agy/file?path="+url.QueryEscape(bigJPG)+"&thumb=360", nil))
	if recBig.Code != http.StatusOK {
		t.Fatalf("oversized jpg HEAD expected 200, got %d", recBig.Code)
	}
	if !strings.HasPrefix(recBig.Header().Get("ETag"), `"v1-`) {
		t.Fatalf("oversized >20MiB jpg must skip t1 and use v1 ETag, got %q", recBig.Header().Get("ETag"))
	}
	if recBig.Header().Get("X-iFlyTerm-Thumb") != "" {
		t.Fatalf("oversized >20MiB jpg must NOT set X-iFlyTerm-Thumb, got %q", recBig.Header().Get("X-iFlyTerm-Thumb"))
	}

	// 5. Pixel-bomb PNG (> 36MP: 7000x6000) & > 12000px edge (12001x10) MUST be rejected by DecodeConfig
	//    without decoding pixels, falling back smoothly to v1 ETag & no X-iFlyTerm-Thumb.
	for _, tc := range []struct {
		name string
		w, h uint32
	}{
		{"bomb_42mp.png", 7000, 6000},
		{"wide_12001.png", 12001, 10},
	} {
		p := filepath.Join(workDir, tc.name)
		raw := buildMinimalPNGHeaderOnly(tc.w, tc.h)
		if err := os.WriteFile(p, raw, 0600); err != nil {
			t.Fatal(err)
		}
		recBomb := httptest.NewRecorder()
		mux.ServeHTTP(recBomb, httptest.NewRequest(http.MethodGet, "/api/agy/file?path="+url.QueryEscape(p)+"&thumb=360", nil))
		if recBomb.Code != http.StatusOK {
			t.Fatalf("%s fallback expected 200, got %d", tc.name, recBomb.Code)
		}
		if !strings.HasPrefix(recBomb.Header().Get("ETag"), `"v1-`) {
			t.Fatalf("%s fallback must use v1 ETag, got %q", tc.name, recBomb.Header().Get("ETag"))
		}
		if recBomb.Header().Get("X-iFlyTerm-Thumb") != "" {
			t.Fatalf("%s fallback must NOT set X-iFlyTerm-Thumb, got %q", tc.name, recBomb.Header().Get("X-iFlyTerm-Thumb"))
		}
		if !bytes.Equal(recBomb.Body.Bytes(), raw) {
			t.Fatalf("%s fallback must return original bytes", tc.name)
		}
	}

	// 6. Corrupted fake .jpg falls back smoothly to original v1 bytes without X-iFlyTerm-Thumb.
	fakeJPG := filepath.Join(workDir, "corrupt.jpg")
	fakeRaw := []byte("not-a-real-jpeg-stream")
	if err := os.WriteFile(fakeJPG, fakeRaw, 0600); err != nil {
		t.Fatal(err)
	}
	recFake := httptest.NewRecorder()
	mux.ServeHTTP(recFake, httptest.NewRequest(http.MethodGet, "/api/agy/file?path="+url.QueryEscape(fakeJPG)+"&thumb=144", nil))
	if recFake.Code != http.StatusOK || !strings.HasPrefix(recFake.Header().Get("ETag"), `"v1-`) || recFake.Header().Get("X-iFlyTerm-Thumb") != "" {
		t.Fatalf("corrupt jpg fallback failed: code=%d etag=%q thumb=%q", recFake.Code, recFake.Header().Get("ETag"), recFake.Header().Get("X-iFlyTerm-Thumb"))
	}
	if !bytes.Equal(recFake.Body.Bytes(), fakeRaw) {
		t.Fatal("corrupt jpg fallback body mismatch")
	}
}

func TestFileThumbExifOrientationsAndAreaScale(t *testing.T) {
	mux, _, tmp := setupFileThumbTestEnv(t)
	workDir := filepath.Join(tmp, "work")
	if err := os.MkdirAll(workDir, 0700); err != nil {
		t.Fatal(err)
	}

	// Raw landscape 400x200 image: TL=Red, TR=Green, BL=Blue, BR=Yellow.
	base := makeCornerMarkerImage(400, 200)

	// Verify parser + transform for both LittleEndian and BigEndian across orientations 1..8.
	type expectCorner struct {
		wantW, wantH int
		tlWant       string // "R", "G", "B", "Y"
	}
	cases := map[uint16]expectCorner{
		1: {144, 72, "R"},
		2: {144, 72, "G"}, // Flip H: TL becomes TR (Green)
		3: {144, 72, "Y"}, // 180: TL becomes BR (Yellow)
		4: {144, 72, "B"}, // Flip V: TL becomes BL (Blue)
		5: {72, 144, "R"}, // Transpose: TL stays TL (Red), dims swap
		6: {72, 144, "B"}, // 90 CW: TL becomes BL (Blue), dims swap to portrait 72x144
		7: {72, 144, "Y"}, // Transverse: TL becomes BR (Yellow), dims swap
		8: {72, 144, "G"}, // 270 CW: TL becomes TR (Green), dims swap to portrait 72x144
	}
	classifyRGB := func(c color.Color) string {
		r16, g16, b16, _ := c.RGBA()
		r, g, b := r16>>8, g16>>8, b16>>8
		switch {
		case r > 180 && g > 180 && b < 100:
			return "Y"
		case r > 180 && g < 100 && b < 100:
			return "R"
		case g > 170 && r < 100 && b < 100:
			return "G"
		case b > 180 && r < 100 && g < 100:
			return "B"
		default:
			return fmt.Sprintf("?(%d,%d,%d)", r, g, b)
		}
	}

	beforeEntries, _ := os.ReadDir(workDir)
	for orient := uint16(1); orient <= 8; orient++ {
		bo := binary.ByteOrder(binary.BigEndian)
		if orient%2 == 0 {
			bo = binary.LittleEndian
		}
		jpgBytes := buildJPEGWithExifOrientation(t, base, orient, bo)
		if gotOrient := parseJPEGExifOrientation(jpgBytes); gotOrient != int(orient) {
			t.Fatalf("parseJPEGExifOrientation(orient=%d) = %d", orient, gotOrient)
		}
		p := filepath.Join(workDir, fmt.Sprintf("exif_%d.jpg", orient))
		if err := os.WriteFile(p, jpgBytes, 0600); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/agy/file?path="+url.QueryEscape(p)+"&thumb=144&inline=1", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("orient=%d: expected 200, got %d: %s", orient, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-iFlyTerm-Thumb") != "144" {
			t.Fatalf("orient=%d: missing X-iFlyTerm-Thumb=144, got %q", orient, rec.Header().Get("X-iFlyTerm-Thumb"))
		}
		if !strings.HasPrefix(rec.Header().Get("ETag"), `"t1-144-`) {
			t.Fatalf("orient=%d: expected t1-144 ETag, got %q", orient, rec.Header().Get("ETag"))
		}
		if rec.Header().Get("Content-Type") != "image/jpeg" {
			t.Fatalf("orient=%d: expected image/jpeg, got %q", orient, rec.Header().Get("Content-Type"))
		}
		if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "sandbox") {
			t.Fatalf("orient=%d: inline=1 must set sandbox CSP", orient)
		}
		dec, _, err := image.Decode(bytes.NewReader(rec.Body.Bytes()))
		if err != nil {
			t.Fatalf("orient=%d: decode thumb failed: %v", orient, err)
		}
		exp := cases[orient]
		if dec.Bounds().Dx() != exp.wantW || dec.Bounds().Dy() != exp.wantH {
			t.Fatalf("orient=%d: got %dx%d, want %dx%d", orient, dec.Bounds().Dx(), dec.Bounds().Dy(), exp.wantW, exp.wantH)
		}
		gotTL := classifyRGB(dec.At(4, 4))
		if gotTL != exp.tlWant {
			t.Fatalf("orient=%d: top-left corner color = %s, want %s", orient, gotTL, exp.tlWant)
		}
	}
	afterEntries, _ := os.ReadDir(workDir)
	if len(afterEntries) != len(beforeEntries)+8 {
		t.Fatalf("thumbnail generation must NOT create extra disk files: before=%d after=%d", len(beforeEntries), len(afterEntries))
	}

	// Transparent PNG -> must encode as image/png preserving alpha and area-averaged red without black fringe.
	transImg := image.NewNRGBA(image.Rect(0, 0, 800, 800))
	for y := 0; y < 800; y++ {
		for x := 0; x < 800; x++ {
			if (x+y)%2 == 0 {
				transImg.SetNRGBA(x, y, color.NRGBA{R: 255, G: 0, B: 0, A: 255})
			} else {
				transImg.SetNRGBA(x, y, color.NRGBA{R: 0, G: 0, B: 0, A: 0})
			}
		}
	}
	transPath := filepath.Join(workDir, "alpha.png")
	var transBuf bytes.Buffer
	if err := png.Encode(&transBuf, transImg); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transPath, transBuf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	recAlpha := httptest.NewRecorder()
	mux.ServeHTTP(recAlpha, httptest.NewRequest(http.MethodGet, "/api/agy/file?path="+url.QueryEscape(transPath)+"&thumb=360", nil))
	if recAlpha.Code != http.StatusOK || recAlpha.Header().Get("Content-Type") != "image/png" || recAlpha.Header().Get("X-iFlyTerm-Thumb") != "360" {
		t.Fatalf("transparent PNG thumb failed: code=%d ct=%q thumb=%q", recAlpha.Code, recAlpha.Header().Get("Content-Type"), recAlpha.Header().Get("X-iFlyTerm-Thumb"))
	}
	decAlpha, _, err := image.Decode(bytes.NewReader(recAlpha.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	center := color.NRGBAModel.Convert(decAlpha.At(180, 180)).(color.NRGBA)
	if center.A < 100 || center.A > 155 || center.R < 240 || center.G > 15 || center.B > 15 {
		t.Fatalf("premultiplied area resize produced dark halo or wrong alpha: %+v", center)
	}

	// Opaque PNG -> must encode as image/jpeg.
	opaquePath := filepath.Join(workDir, "opaque.png")
	var opaqueBuf bytes.Buffer
	if err := png.Encode(&opaqueBuf, makeCornerMarkerImage(800, 600)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(opaquePath, opaqueBuf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	recOp := httptest.NewRecorder()
	mux.ServeHTTP(recOp, httptest.NewRequest(http.MethodGet, "/api/agy/file?path="+url.QueryEscape(opaquePath)+"&thumb=480", nil))
	if recOp.Code != http.StatusOK || recOp.Header().Get("Content-Type") != "image/jpeg" || recOp.Header().Get("X-iFlyTerm-Thumb") != "480" {
		t.Fatalf("opaque PNG thumb failed: code=%d ct=%q thumb=%q", recOp.Code, recOp.Header().Get("Content-Type"), recOp.Header().Get("X-iFlyTerm-Thumb"))
	}
}

func TestFileThumbZeroDecode304HeadAndCtxCancel(t *testing.T) {
	mux, _, tmp := setupFileThumbTestEnv(t)
	workDir := filepath.Join(tmp, "work")
	if err := os.MkdirAll(workDir, 0700); err != nil {
		t.Fatal(err)
	}
	imgPath := filepath.Join(workDir, "photo.jpg")
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, makeCornerMarkerImage(400, 300), &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imgPath, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	wantThumbETag := computeThumbFileETag(360, st)

	// Saturate thumbDecodeSem completely to PROVE 304 and HEAD never touch decode or semaphore.
	thumbDecodeSem <- struct{}{}
	thumbDecodeSem <- struct{}{}
	defer func() {
		<-thumbDecodeSem
		<-thumbDecodeSem
	}()

	reqURL := "/api/agy/file?path=" + url.QueryEscape(imgPath) + "&thumb=360"

	// 1. HEAD ?thumb=360 MUST succeed immediately without blocking on thumbDecodeSem.
	recHead := httptest.NewRecorder()
	mux.ServeHTTP(recHead, httptest.NewRequest(http.MethodHead, reqURL, nil))
	if recHead.Code != http.StatusOK {
		t.Fatalf("HEAD ?thumb=360 expected 200, got %d", recHead.Code)
	}
	if recHead.Header().Get("ETag") != wantThumbETag || recHead.Header().Get("X-iFlyTerm-Thumb") != "360" {
		t.Fatalf("HEAD headers mismatch: etag=%q thumb=%q", recHead.Header().Get("ETag"), recHead.Header().Get("X-iFlyTerm-Thumb"))
	}
	if recHead.Body.Len() != 0 {
		t.Fatalf("HEAD body must be empty, got %d", recHead.Body.Len())
	}

	// 2. GET ?thumb=360 with matching If-None-Match MUST return 304 immediately without decoding.
	req304 := httptest.NewRequest(http.MethodGet, reqURL, nil)
	req304.Header.Set("If-None-Match", wantThumbETag)
	rec304 := httptest.NewRecorder()
	mux.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("GET 304 expected 304, got %d", rec304.Code)
	}
	if rec304.Header().Get("ETag") != wantThumbETag || rec304.Header().Get("X-iFlyTerm-Thumb") != "360" || rec304.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("304 thumb headers mismatch: etag=%q thumb=%q cc=%q", rec304.Header().Get("ETag"), rec304.Header().Get("X-iFlyTerm-Thumb"), rec304.Header().Get("Cache-Control"))
	}

	// 3. Context cancellation while waiting on saturated thumbDecodeSem MUST exit promptly with zero leak.
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		recCancel := httptest.NewRecorder()
		mux.ServeHTTP(recCancel, httptest.NewRequest(http.MethodGet, reqURL, nil).WithContext(ctx))
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("GET ?thumb=360 hung after context cancel while thumbDecodeSem saturated")
	}
	if len(thumbDecodeSem) != 2 {
		t.Fatalf("thumbDecodeSem leaked or corrupted: len=%d, want 2", len(thumbDecodeSem))
	}
}

func TestAgyChatIncrementalAfterSeqAnchor(t *testing.T) {
	// 1. Direct unit tests for sliceChatItemsAfterAnchor.
	items := []AgyChatItem{
		{Seq: 0, ID: "msg-0", Role: "user", Content: "hi", Status: "done"},
		{Seq: 2, ID: "msg-2", Role: "tool", Content: "run", Status: "done"},
		{Seq: 3, ID: "msg-3", Role: "assistant", Content: "mid", Status: "done"},
		{Seq: 5, ID: "msg-5", Role: "assistant", Content: "tail", Status: "done"},
	}

	// Anchor at seq=0 (just before earliest running tool card at seq=2): returns seq 2,3,5.
	delta, hasMore, inc, reset := sliceChatItemsAfterAnchor(items, providerAgy, 0, "msg-0", 40)
	if !inc || reset || hasMore || len(delta) != 3 || delta[0].Seq != 2 || delta[2].Seq != 5 {
		t.Fatalf("anchor seq=0 failed: inc=%v reset=%v hasMore=%v len=%d", inc, reset, hasMore, len(delta))
	}

	// Up-to-date anchor at last item: empty delta, incremental=true, full_reset_required=false.
	delta0, _, inc0, reset0 := sliceChatItemsAfterAnchor(items, providerClaude, 5, "msg-5", 40)
	if !inc0 || reset0 || len(delta0) != 0 {
		t.Fatalf("tail anchor failed: inc=%v reset=%v len=%d", inc0, reset0, len(delta0))
	}

	// Mismatched after_id -> full_reset_required=true with full tail window.
	fb1, _, inc1, reset1 := sliceChatItemsAfterAnchor(items, providerAgy, 2, "wrong-id", 40)
	if inc1 || !reset1 || len(fb1) != 4 {
		t.Fatalf("mismatched after_id must trigger full reset: inc=%v reset=%v len=%d", inc1, reset1, len(fb1))
	}

	// Hidden/non-existent seq (e.g., lastSeq=4 not in visible items) -> full_reset_required=true.
	fb2, _, inc2, reset2 := sliceChatItemsAfterAnchor(items, providerAgy, 4, "msg-4", 40)
	if inc2 || !reset2 || len(fb2) != 4 {
		t.Fatalf("missing seq must trigger full reset: inc=%v reset=%v len=%d", inc2, reset2, len(fb2))
	}

	// Delta exceeds limit -> full_reset_required=true.
	fb3, _, inc3, reset3 := sliceChatItemsAfterAnchor(items, providerAgy, 0, "msg-0", 2)
	if inc3 || !reset3 || len(fb3) != 2 || fb3[0].Seq != 3 || fb3[1].Seq != 5 {
		t.Fatalf("overflow delta must trigger full reset: inc=%v reset=%v items=%+v", inc3, reset3, fb3)
	}

	// AStudio provider -> UNCONDITIONALLY full_reset_required=true even when anchor matches!
	fbAS, _, incAS, resetAS := sliceChatItemsAfterAnchor(items, providerAStudio, 2, "msg-2", 40)
	if incAS || !resetAS || len(fbAS) != 4 {
		t.Fatalf("astudio must ALWAYS require full reset: inc=%v reset=%v len=%d", incAS, resetAS, len(fbAS))
	}

	// 2. HTTP /api/agy/chat end-to-end checks.
	mux, mgr, _ := setupFileThumbTestEnv(t)
	convID := "44444444-4444-4444-8444-444444444455"
	tp := agyTranscriptPath(convID)
	if err := os.MkdirAll(filepath.Dir(tp), 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	lines := strings.Join([]string{
		fmt.Sprintf(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"step 0"}`, now),
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"echo ok","toolSummary":"Echo"}}]}`, now),
		fmt.Sprintf(`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":%q,"content":"ok"}`, now),
		fmt.Sprintf(`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"step 3 reply"}`, now),
		fmt.Sprintf(`{"step_index":4,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"step 4"}`, now),
		fmt.Sprintf(`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"step 5 final"}`, now),
	}, "\n") + "\n"
	if err := os.WriteFile(tp, []byte(lines), 0600); err != nil {
		t.Fatal(err)
	}

	fetch := func(q string) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/agy/chat?"+q, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("/api/agy/chat?%s failed: %d %s", q, rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode json: %v", err)
		}
		return out
	}

	// a) Legacy request without after_seq: 100% backward compatible (no incremental/full_reset_required keys).
	legacy := fetch("conversation_id=" + convID)
	if _, hasInc := legacy["incremental"]; hasInc {
		t.Fatal("legacy request must NOT contain incremental key")
	}
	if _, hasReset := legacy["full_reset_required"]; hasReset {
		t.Fatal("legacy request must NOT contain full_reset_required key")
	}
	rawItems, _ := legacy["items"].([]any)
	if len(rawItems) < 4 {
		t.Fatalf("expected >= 4 parsed items, got %d", len(rawItems))
	}
	firstItem := rawItems[0].(map[string]any)
	firstSeq := int(firstItem["seq"].(float64))
	firstID := firstItem["id"].(string)

	// b) Matching after_seq + after_id -> returns strictly newer items (including earlier tool card).
	incResp := fetch(fmt.Sprintf("conversation_id=%s&after_seq=%d&after_id=%s&limit=40", convID, firstSeq, url.QueryEscape(firstID)))
	if incResp["incremental"] != true || incResp["full_reset_required"] != false {
		t.Fatalf("expected incremental=true full_reset_required=false, got inc=%v reset=%v", incResp["incremental"], incResp["full_reset_required"])
	}
	incItems := incResp["items"].([]any)
	if len(incItems) != len(rawItems)-1 {
		t.Fatalf("expected %d incremental items, got %d", len(rawItems)-1, len(incItems))
	}

	// c) Wrong after_id -> full_reset_required=true.
	badIDResp := fetch(fmt.Sprintf("conversation_id=%s&after_seq=%d&after_id=bad-anchor&limit=40", convID, firstSeq))
	if badIDResp["incremental"] != false || badIDResp["full_reset_required"] != true {
		t.Fatalf("wrong after_id must return full_reset_required=true, got inc=%v reset=%v", badIDResp["incremental"], badIDResp["full_reset_required"])
	}
	if len(badIDResp["items"].([]any)) != len(rawItems) {
		t.Fatalf("full reset must return full tail window (%d items), got %d", len(rawItems), len(badIDResp["items"].([]any)))
	}

	// d) Empty/invalid conversation with after_seq (simulates /clear or session switch) -> full_reset_required=true.
	emptyResp := fetch("after_seq=3&after_id=old-id")
	if emptyResp["incremental"] != false || emptyResp["full_reset_required"] != true {
		t.Fatalf("empty/cleared session with after_seq must return full_reset_required=true, got inc=%v reset=%v", emptyResp["incremental"], emptyResp["full_reset_required"])
	}

	// e) AStudio session HTTP check via in-memory astudioManager cache -> full_reset_required=true.
	asMgr := newAStudioManager(nil, nil)
	asRawID := "thread-inc-test-001"
	asConvID := formatConvID(providerAStudio, asRawID)
	asMgr.mu.Lock()
	asMgr.sessions[asRawID] = &astudioSessionCache{
		Summary: astudioSessionSummaryWire{ID: asRawID, Title: "AStudio Test"},
		Turns: []astudioTurnWire{{
			TurnID: "turn-1",
			State:  "completed",
			Messages: []astudioMessageWire{
				{ID: "u1", Role: "user", Text: "hello"},
				{ID: "a1", Role: "assistant", Text: "world"},
			},
		}},
	}
	asMgr.mu.Unlock()
	mgr.mu.Lock()
	mgr.astudio = asMgr
	mgr.mu.Unlock()

	asSnap := fetch("conversation_id=" + url.QueryEscape(asConvID))
	asItems := asSnap["items"].([]any)
	if len(asItems) < 2 {
		t.Fatalf("expected >= 2 astudio items, got %d", len(asItems))
	}
	asItem0 := asItems[0].(map[string]any)
	asInc := fetch(fmt.Sprintf("conversation_id=%s&after_seq=%d&after_id=%s&limit=40",
		url.QueryEscape(asConvID), int(asItem0["seq"].(float64)), url.QueryEscape(asItem0["id"].(string))))
	if asInc["incremental"] != false || asInc["full_reset_required"] != true {
		t.Fatalf("astudio HTTP /api/agy/chat must ALWAYS return full_reset_required=true, got inc=%v reset=%v", asInc["incremental"], asInc["full_reset_required"])
	}
}

func TestFileDiagLogNoStoreHeader(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", "")
	t.Setenv("WT_MIRROR_STATE_DIR", "")
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("HOME", tmp)

	hub := newDiagHub()
	mux := http.NewServeMux()
	hub.registerRoutes(mux, func(http.ResponseWriter, *http.Request) bool { return true })

	// POST /api/diag/log -> Cache-Control: private, no-store
	postReq := httptest.NewRequest(http.MethodPost, "/api/diag/log", strings.NewReader(`{"report":"diag-line-1","device":"pixel","version":"1.0"}`))
	recPost := httptest.NewRecorder()
	mux.ServeHTTP(recPost, postReq)
	if recPost.Code != http.StatusOK {
		t.Fatalf("POST /api/diag/log expected 200, got %d: %s", recPost.Code, recPost.Body.String())
	}
	if cc := recPost.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("POST /api/diag/log Cache-Control = %q, want 'private, no-store'", cc)
	}

	// GET /api/diag/log -> Cache-Control: private, no-store
	recGet := httptest.NewRecorder()
	mux.ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/api/diag/log", nil))
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/diag/log expected 200, got %d", recGet.Code)
	}
	if cc := recGet.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("GET /api/diag/log Cache-Control = %q, want 'private, no-store'", cc)
	}
}
