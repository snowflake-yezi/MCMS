package receive

import (
	"bytes"
	"encoding/binary"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
)

const previewLimit = 10 << 20
const previewTooLarge = "附件过大，请直接下载查看"

func (api *API) attachmentPreview(w http.ResponseWriter, r *http.Request) {
	anchor, ok := api.readerMessage(w, r)
	if !ok {
		return
	}
	part := routeParam(r, "part")
	for _, att := range anchor.msg.Attachments {
		if part == "" || att.BlobID != part {
			continue
		}
		if att.Size > previewLimit {
			fail(w, 413, previewTooLarge)
			return
		}
		stream, err := anchor.client.Download(r.Context(), part)
		if err != nil {
			fail(w, 502, "暂时无法下载邮件内容")
			return
		}
		defer stream.Close()
		writeAttachmentPreview(w, stream)
		return
	}
	fail(w, 404, "找不到附件")
}

func writeAttachmentPreview(w http.ResponseWriter, src io.Reader) {
	data, err := io.ReadAll(io.LimitReader(src, previewLimit+1))
	if len(data) > previewLimit {
		fail(w, 413, previewTooLarge)
		return
	}
	if err != nil {
		fail(w, 502, "暂时无法读取附件")
		return
	}
	mime := http.DetectContentType(data)
	var width, height int
	switch mime {
	case "image/png", "image/jpeg", "image/gif":
		if cfg, format, err := image.DecodeConfig(bytes.NewReader(data)); err == nil && mime == "image/"+format {
			width, height = cfg.Width, cfg.Height
		}
	case "image/webp":
		width, height = webpDimensions(data)
	}
	if width <= 0 || height <= 0 {
		fail(w, 415, "不支持预览此附件")
		return
	}
	if width > 8192 || height > 8192 || width*height > 32_000_000 {
		fail(w, 413, previewTooLarge)
		return
	}
	h := w.Header()
	h.Set("Content-Type", mime)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cache-Control", "private, no-store")
	h.Set("Content-Disposition", "inline")
	w.Write(data)
}

// RIFF lengths exclude the zero pad byte. Check against the enclosing chunk
// before converting to int or advancing, including for nested ANMF data.
func webpChunk(b []byte) (kind string, payload, rest []byte, ok bool) {
	if len(b) < 8 {
		return
	}
	size := binary.LittleEndian.Uint32(b[4:])
	if size > uint32(len(b)-8) {
		return
	}
	end := 8 + int(size)
	if end%2 != 0 && (end == len(b) || b[end] != 0) {
		return
	}
	return string(b[:4]), b[8:end], b[end+end%2:], true
}

func webpUint24(b []byte) int {
	return int(binary.LittleEndian.Uint16(b)) | int(b[2])<<16
}

func webpFrameSize(kind string, p []byte) (int, int) {
	le := binary.LittleEndian
	switch kind {
	case "VP8 ":
		// Visible key frame, supported version, and a bounded first partition.
		if len(p) > 10 && p[0]&0x19 == 0x10 && string(p[3:6]) == "\x9d\x01\x2a" &&
			webpUint24(p)>>5 > 0 && webpUint24(p)>>5 <= len(p)-10 {
			return int(le.Uint16(p[6:]) & 0x3fff), int(le.Uint16(p[8:]) & 0x3fff)
		}
	case "VP8L":
		if len(p) > 5 && p[0] == 0x2f && p[4]&0xe0 == 0 {
			bits := le.Uint32(p[1:])
			return int(bits&0x3fff) + 1, int((bits>>14)&0x3fff) + 1
		}
	}
	return 0, 0
}

func webpAnimationFrame(p []byte, width, height int, alpha bool) bool {
	if len(p) < 16 || p[15]&0xfc != 0 {
		return false
	}
	x, y := 2*webpUint24(p), 2*webpUint24(p[3:])
	w, h := 1+webpUint24(p[6:]), 1+webpUint24(p[9:])
	if x+w > width || y+h > height {
		return false
	}
	kind, data, rest, ok := webpChunk(p[16:])
	if kind == "ALPH" {
		if !alpha || len(data) < 2 {
			return false
		}
		kind, data, rest, ok = webpChunk(rest)
		if kind != "VP8 " {
			return false
		}
	}
	fw, fh := webpFrameSize(kind, data)
	return ok && len(rest) == 0 && fw == w && fh == h
}

func webpDimensions(b []byte) (int, int) {
	if len(b) < 20 || len(b) > previewLimit || len(b)%2 != 0 || string(b[:4]) != "RIFF" ||
		string(b[8:12]) != "WEBP" || binary.LittleEndian.Uint32(b[4:]) != uint32(len(b)-8) {
		return 0, 0
	}
	kind, p, rest, ok := webpChunk(b[12:])
	if !ok {
		return 0, 0
	}
	if kind != "VP8X" {
		if len(rest) != 0 {
			return 0, 0
		}
		return webpFrameSize(kind, p)
	}
	if len(p) != 10 || p[0]&0xc1 != 0 || webpUint24(p[1:]) != 0 {
		return 0, 0
	}
	w, h := 1+webpUint24(p[4:]), 1+webpUint24(p[7:])
	animated, alpha := p[0]&2 != 0, p[0]&16 != 0
	var animationHeader, haveImage, haveAlpha bool
	for len(rest) > 0 {
		kind, p, rest, ok = webpChunk(rest)
		if !ok {
			return 0, 0
		}
		switch kind {
		case "VP8X":
			return 0, 0
		case "ANIM":
			if !animated || animationHeader || len(p) != 6 {
				return 0, 0
			}
			animationHeader = true
		case "ANMF":
			if !animationHeader || !webpAnimationFrame(p, w, h, alpha) {
				return 0, 0
			}
			haveImage = true
		case "ALPH":
			if animated || !alpha || haveAlpha || haveImage || len(p) < 2 {
				return 0, 0
			}
			haveAlpha = true
		case "VP8 ", "VP8L":
			fw, fh := webpFrameSize(kind, p)
			if animated || haveImage || fw != w || fh != h || haveAlpha && kind != "VP8 " {
				return 0, 0
			}
			haveImage = true
		}
	}
	if !haveImage {
		return 0, 0
	}
	return w, h
}
