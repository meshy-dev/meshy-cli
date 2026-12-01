package files

import (
	"bytes"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"mime"
	"net/http"
	"os"
	"strings"
)

// typeExts are the file extensions of the content types file hosts send
// for images.
var typeExts = map[string]string{
	"image/png":  "png",
	"image/jpeg": "jpg",
	"image/webp": "webp",
	"image/gif":  "gif",
	"image/bmp":  "bmp",
	"image/tiff": "tiff",
	"image/avif": "avif",
}

// imageExt is the extension of an image file from its content type, or,
// when that is not an image type, from its first bytes; "" when neither
// says.
func imageExt(contentType string, head []byte) string {
	if t, _, err := mime.ParseMediaType(contentType); err == nil {
		if ext, ok := typeExts[strings.ToLower(t)]; ok {
			return ext
		}
	}
	return typeExts[http.DetectContentType(head)]
}

// sameFormat reports whether two extensions name one format.
func sameFormat(a, b string) bool {
	norm := func(e string) string {
		switch e {
		case "jpeg":
			return "jpg"
		case "tif":
			return "tiff"
		}
		return e
	}
	return norm(a) == norm(b)
}

// transcodable are the image formats the CLI converts between when a file
// path asks for one the server did not send. Go's standard library reads
// and writes these three; nothing else is worth a dependency.
func transcodable(ext string) bool {
	switch ext {
	case "png", "jpg", "jpeg", "gif":
		return true
	}
	return false
}

// transcode rewrites the image file at src in the format of ext, into a new
// temporary file beside target.
func transcode(src, ext, target string) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	img, _, err := image.Decode(in)
	in.Close()
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	switch ext {
	case "png":
		err = png.Encode(&buf, img)
	case "jpg", "jpeg":
		err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 92})
	case "gif":
		err = gif.Encode(&buf, img, nil)
	}
	if err != nil {
		return "", err
	}
	f, err := createTemp(target)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, &buf)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}
