package bitrix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// DiskFile is a file on the portal's Drive: an attachment of a task or a file
// sent to a chat. ID is the Drive file id, the one OpenFile downloads.
type DiskFile struct {
	ID          ID     `json:"ID"`
	Name        string `json:"NAME"`
	Type        string `json:"TYPE"` // "file" or "folder" in folder listings
	Size        ID     `json:"SIZE"`
	CreatedBy   ID     `json:"CREATED_BY"`
	CreateTime  string `json:"CREATE_TIME"`
	DownloadURL string `json:"DOWNLOAD_URL"`
}

// AttachIDs reads UF_TASK_WEBDAV_FILES: attachment ids as numbers or strings,
// a new file's id with the "n" prefix, and false or null when there are none.
type AttachIDs []string

func (a *AttachIDs) UnmarshalJSON(b []byte) error {
	*a = nil
	var raw []json.RawMessage
	if json.Unmarshal(b, &raw) != nil {
		return nil // false, null, ""
	}
	for _, r := range raw {
		var id ID
		if json.Unmarshal(r, &id) == nil && id != "" {
			*a = append(*a, string(id))
		}
	}
	return nil
}

// TaskAttachments reads the files attached to the task itself (not those sent
// to its chat): their Drive ids, names and sizes.
func (c *Client) TaskAttachments(ctx context.Context, t Task) ([]DiskFile, error) {
	var out []DiskFile
	for _, a := range t.Files {
		f, err := c.attachment(ctx, a)
		if err != nil {
			return out, fmt.Errorf("attachment %s: %w", a, err)
		}
		out = append(out, f)
	}
	return out, nil
}

// attachment resolves one UF_TASK_WEBDAV_FILES value. The documented way is
// disk.attachedObject.get with the prefix removed; a value with the "n" prefix
// may also be the Drive file id itself, so that is tried when the first fails.
func (c *Client) attachment(ctx context.Context, raw string) (DiskFile, error) {
	num := strings.TrimPrefix(raw, "n")
	if _, err := strconv.ParseInt(num, 10, 64); err != nil {
		return DiskFile{}, fmt.Errorf("not an id")
	}
	var a struct {
		ObjectID   ID     `json:"OBJECT_ID"`
		Name       string `json:"NAME"`
		Size       ID     `json:"SIZE"`
		CreatedBy  ID     `json:"CREATED_BY"`
		CreateTime string `json:"CREATE_TIME"`
	}
	err := c.Call(ctx, "disk.attachedObject.get", url.Values{"id": {num}}, &a)
	if err == nil && a.ObjectID.Int() > 0 {
		return DiskFile{ID: a.ObjectID, Name: a.Name, Type: "file", Size: a.Size, CreatedBy: a.CreatedBy, CreateTime: a.CreateTime}, nil
	}
	if strings.HasPrefix(raw, "n") {
		if f, ferr := c.DiskFileInfo(ctx, mustInt(num)); ferr == nil {
			f.DownloadURL = ""
			return f, nil
		}
	}
	if err == nil {
		err = errors.New("the portal returned no file")
	}
	return DiskFile{}, err
}

func mustInt(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

// DiskFileInfo is disk.file.get: the file's name, size and download link.
func (c *Client) DiskFileInfo(ctx context.Context, id int64) (DiskFile, error) {
	var f DiskFile
	err := c.Call(ctx, "disk.file.get", url.Values{"id": {strconv.FormatInt(id, 10)}}, &f)
	var ae *APIError
	if errors.As(err, &ae) && (strings.Contains(ae.Code, "NOT_FOUND") || strings.Contains(ae.Code, "ACCESS")) {
		return f, fmt.Errorf("%w (%s)", ErrFileNotFound, ae.Code)
	}
	if err == nil && f.ID.Int() == 0 {
		err = ErrFileNotFound
	}
	return f, err
}

// ErrFileNotFound: no such file, or this account cannot see it.
var ErrFileNotFound = errors.New("file not found or not visible to this account")

// maxChatFiles bounds how much of a chat's folder is listed.
const maxChatFiles = 500

// ChatFiles lists the files sent to a chat, from the chat's Drive folder
// (im.disk.folder.get, then disk.folder.getchildren), newest first. A chat
// nobody sent a file to has no folder yet: that is no files, not an error.
func (c *Client) ChatFiles(ctx context.Context, chatID int64) ([]DiskFile, error) {
	var folder struct {
		ID       ID `json:"ID"`
		FolderID ID `json:"folder_id"` // the older documented name
	}
	if err := c.Call(ctx, "im.disk.folder.get", url.Values{"CHAT_ID": {strconv.FormatInt(chatID, 10)}}, &folder); err != nil {
		return nil, fmt.Errorf("chat folder: %w", err)
	}
	id := folder.ID.Int()
	if id == 0 {
		id = folder.FolderID.Int()
	}
	if id == 0 {
		return nil, nil
	}
	var out []DiskFile
	for start := 0; len(out) < maxChatFiles; {
		v := url.Values{"id": {strconv.FormatInt(id, 10)}, "order[CREATE_TIME]": {"DESC"}, "start": {strconv.Itoa(start)}}
		var page []DiskFile
		next, err := c.callPaged(ctx, "disk.folder.getchildren", v, &page)
		if err != nil {
			return out, fmt.Errorf("chat files: %w", err)
		}
		for _, f := range page {
			if f.Type == "" || f.Type == "file" {
				f.DownloadURL = "" // a signed link, not for the caller
				out = append(out, f)
			}
		}
		if next <= start || len(page) == 0 {
			break
		}
		start = next
	}
	return out, nil
}

// ChatFile is one entry of the "files" of im.dialog.messages.get.
type ChatFile struct {
	ID         ID     `json:"id"`
	Name       string `json:"name"`
	Type       string `json:"type"` // image, video, audio, file
	Size       ID     `json:"size"`
	AuthorID   ID     `json:"authorId"`
	AuthorName string `json:"authorName"`
	Date       string `json:"date"`
}

// ChatFiles reads "files" as a list or as an object keyed by file id; an
// empty PHP array comes as [].
type ChatFileList []ChatFile

func (l *ChatFileList) UnmarshalJSON(b []byte) error {
	*l = nil
	var list []ChatFile
	if json.Unmarshal(b, &list) == nil {
		*l = list
		return nil
	}
	var byID map[string]ChatFile
	if json.Unmarshal(b, &byID) == nil {
		for _, f := range byID {
			*l = append(*l, f)
		}
	}
	return nil
}

// FileIDs reads FILE_ID out of a message's params.
func FileIDs(params json.RawMessage) []int64 {
	var p struct {
		FileID []ID `json:"FILE_ID"`
	}
	if json.Unmarshal(params, &p) != nil {
		return nil
	}
	var out []int64
	for _, id := range p.FileID {
		if n := id.Int(); n > 0 {
			out = append(out, n)
		}
	}
	return out
}

// Download is an open file from the portal. Close it.
type Download struct {
	Name        string
	ContentType string
	Size        int64 // -1 when unknown
	Body        io.ReadCloser
}

// OpenFile downloads a Drive file this account can see. It tries the link
// disk.file.get gives, then the portal's own download page; both are signed
// in with the session cookies. A login page or other HTML in place of the
// file counts as a failure.
func (c *Client) OpenFile(ctx context.Context, id int64) (Download, error) {
	f, err := c.DiskFileInfo(ctx, id)
	if err != nil {
		return Download{}, err
	}
	var tries []string
	if f.DownloadURL != "" {
		tries = append(tries, f.DownloadURL)
	}
	tries = append(tries, fmt.Sprintf("%s/disk/downloadFile/%d/?&ncc=1", c.base.String(), id))
	var errs []error
	for _, u := range tries {
		d, err := c.fetch(ctx, u)
		if err == nil {
			if d.Name == "" {
				d.Name = f.Name
			}
			if d.Size < 0 && f.Size.Int() > 0 {
				d.Size = f.Size.Int()
			}
			return d, nil
		}
		errs = append(errs, err)
	}
	return Download{}, fmt.Errorf("download %d: %w", id, errors.Join(errs...))
}

// downloader is the REST client without its 30 s timeout: a large file takes
// longer, and the caller's context bounds it.
func (c *Client) downloader() *http.Client {
	return &http.Client{
		Transport:     c.http.Transport,
		Jar:           c.jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// fetch GETs u, following up to 5 redirects. Cookies go only to the portal
// (the jar is per host); a redirect to storage elsewhere is followed without
// them.
func (c *Client) fetch(ctx context.Context, raw string) (Download, error) {
	u, err := c.base.Parse(raw)
	if err != nil {
		return Download{}, err
	}
	if u.Host != c.base.Host {
		return Download{}, fmt.Errorf("the link is not on the portal: %s", u.Host)
	}
	for hop := 0; hop < 6; hop++ {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		req.Header.Set("User-Agent", userAgent)
		if u.Host == c.base.Host {
			req.Header.Set("Referer", c.base.String()+"/online/")
		}
		resp, err := c.downloader().Do(req)
		if err != nil {
			return Download{}, err
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			resp.Body.Close()
			next, err := u.Parse(resp.Header.Get("Location"))
			if err != nil || next.String() == "" {
				return Download{}, fmt.Errorf("bad redirect")
			}
			if next.Host == c.base.Host && strings.Contains(next.Path, "/auth") {
				return Download{}, ErrUnauthorized
			}
			u = next
			continue
		}
		ct := resp.Header.Get("Content-Type")
		if resp.StatusCode != http.StatusOK || strings.HasPrefix(ct, "text/html") || strings.HasPrefix(ct, "application/json") {
			resp.Body.Close()
			return Download{}, fmt.Errorf("status %d, %s: not the file", resp.StatusCode, ct)
		}
		d := Download{ContentType: ct, Size: resp.ContentLength, Body: resp.Body}
		if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
			d.Name = params["filename"]
		}
		return d, nil
	}
	return Download{}, fmt.Errorf("too many redirects")
}
