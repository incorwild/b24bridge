package mcpserver

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

const (
	maxFile       = 200 << 20 // the most file_get saves
	maxInlineText = 256 << 10 // text returned in the result itself
	maxInlineImg  = 4 << 20   // image returned in the result itself
)

func addFileTools(s *server.MCPServer, h *handlers) {
	s.AddTool(mcp.NewTool("file_get",
		mcp.WithDescription("Download a file of a task or a chat by its id: the ids are in task_get \"files\" (attached to the task, or sent to its chat) and in chat_history messages' \"files\". Saves it on the bridge's computer and returns the path; the text of a text file and a picture come in the result too. Read other files (PDF, documents) from the path."),
		mcp.WithNumber("file_id", mcp.Required()),
		mcp.WithReadOnlyHintAnnotation(true),
	), h.fileGet)
}

// filesDir is where file_get saves files.
func (h *handlers) filesDir() string {
	if h.d.FilesDir != "" {
		return h.d.FilesDir
	}
	if d, err := os.UserCacheDir(); err == nil {
		return filepath.Join(d, "b24bridge", "files")
	}
	return filepath.Join(os.TempDir(), "b24bridge-files")
}

// safeName keeps a file name inside its folder.
func safeName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == 0 || r < ' ' {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return "file"
	}
	return name
}

type fileInfo struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	ContentType string `json:"content_type"`
	Path        string `json:"path"`
	Text        string `json:"text,omitempty"`
}

func (h *handlers) fileGet(ctx context.Context, r mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	id := int64(r.GetInt("file_id", 0))
	if id <= 0 {
		return errResult(fmt.Errorf("file_id is required"))
	}
	d, err := h.d.B24.OpenFile(ctx, id)
	if err != nil {
		return errResult(err)
	}
	defer d.Body.Close()
	if d.Size > maxFile {
		return errResult(fmt.Errorf("the file is %d MiB, more than file_get takes (200 MiB)", d.Size>>20))
	}
	dir := filepath.Join(h.filesDir(), strconv.FormatInt(id, 10))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return errResult(err)
	}
	path := filepath.Join(dir, safeName(d.Name))
	tmp, err := os.CreateTemp(dir, ".part-*")
	if err != nil {
		return errResult(err)
	}
	n, err := io.Copy(tmp, io.LimitReader(d.Body, maxFile+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxFile {
		err = fmt.Errorf("the file is more than file_get takes (200 MiB)")
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return errResult(err)
	}

	info := fileInfo{ID: id, Name: d.Name, Size: n, Path: path, ContentType: contentType(d.ContentType, d.Name)}
	var image []byte
	if n <= maxInlineText || (strings.HasPrefix(info.ContentType, "image/") && n <= maxInlineImg) {
		data, err := os.ReadFile(path)
		if err == nil {
			switch {
			case strings.HasPrefix(info.ContentType, "image/"):
				image = data
			case isText(info.ContentType, data):
				info.Text = string(data)
			}
		}
	}
	res := structured(info, fmt.Sprintf("%s, %d bytes, saved to %s", info.Name, n, path))
	if image != nil {
		res.Content = append(res.Content, mcp.NewImageContent(base64.StdEncoding.EncodeToString(image), info.ContentType))
	}
	return res, nil
}

// contentType prefers a specific type from the portal, then the extension.
func contentType(got, name string) string {
	got = strings.TrimSpace(strings.Split(got, ";")[0])
	if got != "" && got != "application/octet-stream" && got != "application/force-download" {
		return got
	}
	if t := mime.TypeByExtension(strings.ToLower(filepath.Ext(name))); t != "" {
		return strings.TrimSpace(strings.Split(t, ";")[0])
	}
	if got == "" {
		return "application/octet-stream"
	}
	return got
}

var textTypes = []string{"application/json", "application/xml", "application/x-yaml", "application/yaml",
	"application/javascript", "application/sql", "application/x-sh"}

func isText(ct string, data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	if strings.HasPrefix(ct, "text/") {
		return true
	}
	for _, t := range textTypes {
		if ct == t {
			return true
		}
	}
	// Unknown type: text when the content sniffs as text.
	return ct == "application/octet-stream" && strings.HasPrefix(http.DetectContentType(data), "text/plain")
}
