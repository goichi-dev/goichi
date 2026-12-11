package core

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
)

const defaultUploadMax = 10 << 20

var (
	// ErrUploadTooLarge is returned by SaveUpload for a file over MaxSize.
	ErrUploadTooLarge = errors.New("upload too large")
	// ErrUploadType is returned by SaveUpload for content of a type not in Types.
	ErrUploadType = errors.New("upload type not allowed")

	uploadExt = map[string]string{
		"image/png":       ".png",
		"image/jpeg":      ".jpg",
		"image/gif":       ".gif",
		"image/webp":      ".webp",
		"image/bmp":       ".bmp",
		"application/pdf": ".pdf",
		"application/zip": ".zip",
		"text/plain":      ".txt",
		"text/csv":        ".csv",
		"audio/mpeg":      ".mp3",
		"audio/wave":      ".wav",
		"video/mp4":       ".mp4",
		"video/webm":      ".webm",
	}
)

// UploadRules limits what SaveUpload accepts.
type UploadRules struct {
	// MaxSize is the largest file accepted, in bytes. Default 10 MiB.
	MaxSize int64
	// Types are the accepted media types, such as "image/png", judged from
	// the file's content and never from its name or the client's
	// Content-Type. Nothing is accepted while Types is empty.
	Types []string
}

// SaveUpload stores an uploaded file in dir under a new random name and
// returns that name. The client's file name is never used, so it cannot
// reach outside dir, overwrite a file or pick an executable extension; the
// extension comes from the detected type (".bin" when there is none for it).
// The type is detected from the first 512 bytes as http.DetectContentType
// does, which recognises common images, audio, video, PDF, ZIP and text but
// not SVG, office documents or anything it reports as
// application/octet-stream. The file is written with mode 0600 inside dir
// opened as an os.Root, so a symbolic link cannot redirect it. A file over
// MaxSize returns ErrUploadTooLarge, a type not in Types ErrUploadType;
// nothing is left in dir on any error.
func (c *Context) SaveUpload(file *multipart.FileHeader, dir string, rules UploadRules) (string, error) {
	limit := rules.MaxSize
	if limit <= 0 {
		limit = defaultUploadMax
	}
	if file.Size > limit {
		return "", ErrUploadTooLarge
	}
	src, err := file.Open()
	if err != nil {
		return "", err
	}
	defer src.Close()

	head := make([]byte, 512)
	n, err := io.ReadFull(src, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return "", err
	}
	head = head[:n]
	mt, _, _ := mime.ParseMediaType(http.DetectContentType(head))
	allowed := false
	for _, t := range rules.Types {
		if t == mt {
			allowed = true
			break
		}
	}
	if !allowed {
		return "", ErrUploadType
	}

	ext, ok := uploadExt[mt]
	if !ok {
		ext = ".bin"
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	name := hex.EncodeToString(b) + ext

	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	dst, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	written, err := io.Copy(dst, io.LimitReader(io.MultiReader(bytes.NewReader(head), src), limit+1))
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err == nil && written > limit {
		err = ErrUploadTooLarge
	}
	if err != nil {
		_ = root.Remove(name)
		return "", err
	}
	return name, nil
}
