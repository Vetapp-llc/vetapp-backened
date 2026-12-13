package handlers

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
)

func photoRequest(t *testing.T, data []byte) (*httptest.ResponseRecorder, *http.Request) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, _ := mw.CreateFormFile("file", "photo.jpg")
	part.Write(data)
	mw.Close()
	r := httptest.NewRequest(http.MethodPut, "/api/photos/me", &body)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	return httptest.NewRecorder(), r
}

func encode(t *testing.T, w, h int, asPNG bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if asPNG {
		png.Encode(&buf, img)
	} else {
		jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80})
	}
	return buf.Bytes()
}

func TestReadPhoto(t *testing.T) {
	cases := []struct {
		name   string
		data   []byte
		ok     bool
		status int
	}{
		{"small jpeg", encode(t, 512, 512, false), true, 0},
		{"png rejected", encode(t, 64, 64, true), false, http.StatusBadRequest},
		{"too many pixels", encode(t, 2049, 10, false), false, http.StatusBadRequest},
		{"not an image", []byte("<script>alert(1)</script>"), false, http.StatusBadRequest},
		{"too large", append(encode(t, 8, 8, false), make([]byte, maxPhotoBytes)...), false, http.StatusRequestEntityTooLarge},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w, r := photoRequest(t, c.data)
			_, ok := readPhoto(w, r)
			if ok != c.ok {
				t.Fatalf("ok = %v, want %v (status %d)", ok, c.ok, w.Code)
			}
			if !ok && w.Code != c.status {
				t.Fatalf("status = %d, want %d", w.Code, c.status)
			}
		})
	}
}
