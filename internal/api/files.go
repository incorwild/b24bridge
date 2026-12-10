package api

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"

	"b24bridge/internal/bitrix"
)

// MaxDownload bounds a file passed through GET /file/{id}.
const MaxDownload = 200 << 20

// GET /file/{id} downloads a Drive file: an attachment of a task or a file of
// a chat, by the id GET /task/{id} lists in "files" (or the id of a chat
// message's file).
func (s *Server) fileGet(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(w, r, "id")
	if !ok {
		return
	}
	d, err := s.B24.OpenFile(r.Context(), id)
	if errors.Is(err, bitrix.ErrFileNotFound) {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		writeB24Err(w, err)
		return
	}
	defer d.Body.Close()
	if d.Size > MaxDownload {
		writeErr(w, http.StatusRequestEntityTooLarge, "the file is larger than 200 MiB")
		return
	}
	ct := d.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": d.Name}))
	if d.Size >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(d.Size, 10))
	}
	io.Copy(w, io.LimitReader(d.Body, MaxDownload))
}
