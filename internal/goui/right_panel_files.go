package goui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"net/url"
	"os"
	"os/exec"
	posixpath "path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SurTeam/Water/internal/goclient"
	"github.com/google/uuid"
	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/text/v2"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

type paneContextMenu struct {
	kind        string // "pane" or "workspace"
	pos         image.Point
	rect        image.Rectangle
	connID      uuid.UUID
	workspaceID uuid.UUID
	paneID      uuid.UUID
	hasDefault  bool
	isRemote    bool
}

const (
	maxFileBrowserEntries = 400
	maxPreviewBytes       = 128 * 1024
	maxImagePreviewBytes  = 32 * 1024 * 1024
	maxHashCheckBytes     = 8 * 1024 * 1024
	maxPDFPreviewPages    = 24
	minPreviewZoom        = 0.25
	maxPreviewZoom        = 5.0
)

type previewPinchEvent struct {
	delta float64
	pos   image.Point
}

type previewKind uint8

const (
	previewKindNone previewKind = iota
	previewKindText
	previewKindMarkdown
	previewKindImage
	previewKindPDF
	previewKindBinary
	previewKindError
)

type rightFileEntry struct {
	name  string
	path  string
	isDir bool
	size  int64
}

type rightFilesState struct {
	mu                   sync.Mutex
	session              *goclient.Session
	rootDir              string
	currentDir           string
	dirDigest            string
	dirGen               uint64
	dirLoading           bool
	dirError             string
	showHidden           bool
	entries              []rightFileEntry
	scroll               int
	contentHeight        int
	listRect             image.Rectangle
	previewPath          string
	previewName          string
	previewKind          previewKind
	previewContent       string
	previewMeta          string
	previewError         string
	previewLoading       bool
	previewBinary        bool
	previewMarkdown      bool
	previewPages         []image.Image
	previewTextures      []*ebiten.Image
	previewTexturesDirty bool
	previewGen           uint64
	previewModTime       time.Time
	previewSize          int64
	previewHash          [32]byte
	previewHasHash       bool
	previewZoom          float64
	previewScroll        int
	previewScrollX       int
	previewContentWidth  int
	previewContentHeight int
	previewRect          image.Rectangle
	pdfRenderer          func(ctx context.Context, path string, maxPages int) ([]image.Image, error)
}

func isPOSIXStylePath(p string) bool {
	return strings.HasPrefix(p, "/")
}

func cleanBrowserPath(p string) string {
	if isPOSIXStylePath(p) {
		return posixpath.Clean(p)
	}
	return filepath.Clean(p)
}

func dirBrowserPath(p string) string {
	if isPOSIXStylePath(p) {
		return posixpath.Dir(p)
	}
	return filepath.Dir(p)
}

func baseBrowserPath(p string) string {
	if isPOSIXStylePath(p) {
		return posixpath.Base(p)
	}
	return filepath.Base(p)
}

func relBrowserPath(root, target string) (string, bool) {
	if isPOSIXStylePath(root) && isPOSIXStylePath(target) {
		r := posixpath.Clean(root)
		t := posixpath.Clean(target)
		if r == t {
			return ".", true
		}
		prefix := r
		if !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		if strings.HasPrefix(t, prefix) {
			return strings.TrimPrefix(t, prefix), true
		}
		return "", false
	}
	rel, err := filepath.Rel(root, target)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", false
	}
	return rel, true
}

func (w *EbitengineWindow) ensureRightFiles(cwd string) *rightFilesState {
	return w.ensureRightFilesForClient(nil, cwd)
}

func (w *EbitengineWindow) ensureRightFilesForClient(c *WorkspaceClient, cwd string) *rightFilesState {
	var sess *goclient.Session
	if c != nil {
		sess = c.session
	}
	w.chatMu.Lock()
	if w.rightFiles == nil {
		w.rightFiles = &rightFilesState{}
	}
	st := w.rightFiles
	needWatch := w.rightFilesWatchCancel == nil
	var watchCtx context.Context
	if needWatch {
		var cancel context.CancelFunc
		watchCtx, cancel = context.WithCancel(context.Background())
		w.rightFilesWatchCancel = cancel
	}
	w.chatMu.Unlock()

	if needWatch {
		go w.watchRightFilesLoop(watchCtx)
	}

	st.mu.Lock()
	sessionChanged := st.session != sess
	rootDir := st.rootDir
	curDir := st.currentDir
	needReload := false
	if sessionChanged {
		st.session = sess
		st.rootDir = ""
		st.currentDir = ""
		st.entries = nil
		st.dirDigest = ""
		st.dirError = ""
		st.dirLoading = false
		st.scroll = 0
		st.previewPath = ""
		st.previewName = ""
		st.previewKind = previewKindNone
		st.previewContent = ""
		st.previewMeta = ""
		st.previewError = ""
		st.previewLoading = false
		st.previewPages = nil
		st.previewTexturesDirty = true
		st.previewGen++
		rootDir = ""
		curDir = ""
	}
	if cwd != "" && rootDir != cwd {
		st.rootDir = cwd
		st.currentDir = cwd
		st.entries = nil
		st.dirDigest = ""
		st.dirError = ""
		st.scroll = 0
		needReload = true
	} else if curDir == "" && cwd != "" {
		st.currentDir = cwd
		st.entries = nil
		st.dirDigest = ""
		st.dirError = ""
		needReload = true
	}
	st.mu.Unlock()

	if needReload {
		st.triggerReload(w.invalidateOutput)
	}
	return st
}

func (w *EbitengineWindow) watchRightFilesLoop(ctx context.Context) {
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !w.isChatVisible() {
				continue
			}
			tab := w.currentRightPanelTab()
			if tab != "files" && tab != "preview" {
				continue
			}
			w.chatMu.Lock()
			st := w.rightFiles
			w.chatMu.Unlock()
			if st != nil {
				st.checkForUpdates(w.invalidateOutput)
			}
		}
	}
}

func readDirSnapshot(dir string, showHidden bool) ([]rightFileEntry, string) {
	if dir == "" {
		return nil, ""
	}
	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		return nil, ""
	}
	var dirs, files []rightFileEntry
	var digestParts []string
	for _, e := range dirEntries {
		name := e.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		var sz int64
		var modNano int64
		entryPath := filepath.Join(dir, name)
		isDir := e.IsDir()
		if e.Type()&os.ModeSymlink != 0 {
			if info, err := os.Stat(entryPath); err == nil {
				isDir = info.IsDir()
				sz = info.Size()
				modNano = info.ModTime().UnixNano()
			}
		} else if info, err := e.Info(); err == nil {
			sz = info.Size()
			modNano = info.ModTime().UnixNano()
		}
		entry := rightFileEntry{
			name:  name,
			path:  entryPath,
			isDir: isDir,
			size:  sz,
		}
		if entry.isDir {
			dirs = append(dirs, entry)
		} else {
			files = append(files, entry)
		}
		digestParts = append(digestParts, fmt.Sprintf("%t:%s:%d:%d", entry.isDir, name, sz, modNano))
	}
	sort.Slice(dirs, func(i, j int) bool { return strings.ToLower(dirs[i].name) < strings.ToLower(dirs[j].name) })
	sort.Slice(files, func(i, j int) bool { return strings.ToLower(files[i].name) < strings.ToLower(files[j].name) })
	sort.Strings(digestParts)
	all := append(dirs, files...)
	if len(all) > maxFileBrowserEntries {
		all = all[:maxFileBrowserEntries]
	}
	return all, strings.Join(digestParts, "|")
}

type remoteFSStat struct {
	IsDir   bool
	Size    int64
	ModTime time.Time
	Hash    [32]byte
	HasHash bool
}

func readDirSnapshotFromSession(sess *goclient.Session, dir string, showHidden bool) ([]rightFileEntry, string, error) {
	if sess == nil || dir == "" {
		return nil, "", fmt.Errorf("missing session or directory")
	}
	var resp struct {
		Path    string `json:"path"`
		Digest  string `json:"digest"`
		Entries []struct {
			Name  string `json:"name"`
			Path  string `json:"path"`
			IsDir bool   `json:"is_dir"`
			Size  int64  `json:"size"`
		} `json:"entries"`
	}
	if err := sess.CallTimeout("fs.list", map[string]any{
		"path":        dir,
		"max_entries": maxFileBrowserEntries,
		"show_hidden": showHidden,
	}, &resp, 5*time.Second); err != nil {
		return nil, "", err
	}
	entries := make([]rightFileEntry, 0, len(resp.Entries))
	for _, e := range resp.Entries {
		if !showHidden && strings.HasPrefix(e.Name, ".") {
			continue
		}
		entries = append(entries, rightFileEntry{
			name:  e.Name,
			path:  e.Path,
			isDir: e.IsDir,
			size:  e.Size,
		})
	}
	return entries, resp.Digest, nil
}

func statFileFromSession(sess *goclient.Session, target string, includeHash bool) (remoteFSStat, error) {
	var out remoteFSStat
	if sess == nil || target == "" {
		return out, fmt.Errorf("missing session or path")
	}
	var resp struct {
		IsDir           bool   `json:"is_dir"`
		Size            int64  `json:"size"`
		ModTimeUnixNano int64  `json:"mod_time_unix_nano"`
		SHA256          string `json:"sha256"`
	}
	if err := sess.CallTimeout("fs.stat", map[string]any{
		"path":           target,
		"include_hash":   includeHash,
		"max_hash_bytes": maxHashCheckBytes,
	}, &resp, 5*time.Second); err != nil {
		return out, err
	}
	out.IsDir = resp.IsDir
	out.Size = resp.Size
	if resp.ModTimeUnixNano != 0 {
		out.ModTime = time.Unix(0, resp.ModTimeUnixNano)
	}
	if resp.SHA256 != "" {
		if raw, err := hex.DecodeString(resp.SHA256); err == nil && len(raw) == sha256.Size {
			copy(out.Hash[:], raw)
			out.HasHash = true
		}
	}
	return out, nil
}

func readFileBytesFromSession(sess *goclient.Session, target string, maxTotal int64) ([]byte, int64, time.Time, bool, error) {
	if sess == nil || target == "" {
		return nil, 0, time.Time{}, false, fmt.Errorf("missing session or path")
	}
	const chunkSize int64 = 4 * 1024 * 1024
	var out []byte
	var offset int64
	var fileSize int64
	var modTime time.Time
	var truncated bool
	for {
		remaining := maxTotal - int64(len(out))
		if remaining <= 0 {
			break
		}
		want := remaining
		if want > chunkSize {
			want = chunkSize
		}
		var resp struct {
			Size            int64  `json:"size"`
			ModTimeUnixNano int64  `json:"mod_time_unix_nano"`
			DataBase64      string `json:"data_base64"`
			Truncated       bool   `json:"truncated"`
		}
		if err := sess.CallTimeout("fs.read", map[string]any{
			"path":      target,
			"offset":    offset,
			"max_bytes": want,
		}, &resp, 10*time.Second); err != nil {
			return nil, 0, time.Time{}, false, err
		}
		fileSize = resp.Size
		if resp.ModTimeUnixNano != 0 {
			modTime = time.Unix(0, resp.ModTimeUnixNano)
		}
		chunk, err := base64.StdEncoding.DecodeString(resp.DataBase64)
		if err != nil {
			return nil, 0, time.Time{}, false, err
		}
		out = append(out, chunk...)
		offset += int64(len(chunk))
		truncated = resp.Truncated
		if !resp.Truncated || len(chunk) == 0 {
			break
		}
	}
	return out, fileSize, modTime, truncated, nil
}

func (st *rightFilesState) triggerReload(onUpdate func()) {
	st.mu.Lock()
	sess := st.session
	dir := st.currentDir
	showHidden := st.showHidden
	st.dirGen++
	gen := st.dirGen
	if sess == nil {
		st.dirLoading = false
		st.dirError = ""
		st.mu.Unlock()
		all, digest := readDirSnapshot(dir, showHidden)
		st.mu.Lock()
		if st.dirGen == gen {
			st.entries = all
			st.dirDigest = digest
		}
		st.mu.Unlock()
		return
	}
	st.dirLoading = true
	st.dirError = ""
	st.mu.Unlock()
	if onUpdate != nil {
		onUpdate()
	}
	go func() {
		all, digest, err := readDirSnapshotFromSession(sess, dir, showHidden)
		st.mu.Lock()
		if st.dirGen == gen {
			st.dirLoading = false
			if err != nil {
				st.entries = nil
				st.dirDigest = ""
				st.dirError = err.Error()
			} else {
				st.entries = all
				st.dirDigest = digest
				st.dirError = ""
			}
		}
		st.mu.Unlock()
		if onUpdate != nil {
			onUpdate()
		}
	}()
}

func (st *rightFilesState) reloadEntries() {
	st.mu.Lock()
	sess := st.session
	dir := st.currentDir
	showHidden := st.showHidden
	st.dirGen++
	gen := st.dirGen
	st.mu.Unlock()
	if sess != nil {
		all, digest, err := readDirSnapshotFromSession(sess, dir, showHidden)
		st.mu.Lock()
		if st.dirGen == gen {
			st.dirLoading = false
			if err != nil {
				st.entries = nil
				st.dirDigest = ""
				st.dirError = err.Error()
			} else {
				st.entries = all
				st.dirDigest = digest
				st.dirError = ""
			}
		}
		st.mu.Unlock()
		return
	}
	all, digest := readDirSnapshot(dir, showHidden)
	st.mu.Lock()
	if st.dirGen == gen {
		st.entries = all
		st.dirDigest = digest
		st.dirError = ""
	}
	st.mu.Unlock()
}

func isPreviewImageExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".tif", ".tiff":
		return true
	default:
		return false
	}
}

func fileSHA256IfSmall(path string, size int64) ([32]byte, bool) {
	var zero [32]byte
	if size < 0 || size > maxHashCheckBytes {
		return zero, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return zero, false
	}
	return sha256.Sum256(data), true
}

func (st *rightFilesState) openPreview(path string) {
	st.loadPreview(path, false, nil)
}

func (st *rightFilesState) openPreviewWithNotify(path string, onUpdate func()) {
	st.loadPreview(path, false, onUpdate)
}

func (st *rightFilesState) loadPreview(path string, preserveScroll bool, onUpdate func()) {
	st.mu.Lock()
	sess := st.session
	st.mu.Unlock()
	if sess != nil {
		st.loadRemotePreview(sess, path, preserveScroll, onUpdate)
		return
	}
	info, statErr := os.Stat(path)
	var modTime time.Time
	var fileSize int64
	var hash [32]byte
	var hasHash bool
	if statErr == nil {
		modTime = info.ModTime()
		fileSize = info.Size()
		hash, hasHash = fileSHA256IfSmall(path, fileSize)
	}

	ext := strings.ToLower(filepath.Ext(path))

	st.mu.Lock()
	samePath := st.previewPath == path
	st.previewPath = path
	st.previewName = filepath.Base(path)
	if !preserveScroll || !samePath {
		st.previewZoom = 1.0
		st.previewScroll = 0
		st.previewScrollX = 0
	} else if st.previewZoom <= 0 {
		st.previewZoom = 1.0
	}
	st.previewModTime = modTime
	st.previewSize = fileSize
	st.previewHash = hash
	st.previewHasHash = hasHash
	st.previewGen++
	gen := st.previewGen
	renderer := st.pdfRenderer
	if renderer == nil {
		renderer = defaultRenderPDFPages
	}
	st.mu.Unlock()

	if statErr != nil {
		st.mu.Lock()
		if st.previewGen == gen {
			st.previewKind = previewKindError
			st.previewError = statErr.Error()
			st.previewContent = statErr.Error()
			st.previewMeta = ""
			st.previewLoading = false
			st.previewBinary = false
			st.previewMarkdown = false
			st.previewPages = nil
			st.previewTexturesDirty = true
		}
		st.mu.Unlock()
		if onUpdate != nil {
			onUpdate()
		}
		return
	}

	// 1. Image files (PNG / JPEG / GIF / WebP / BMP / TIFF).
	if isPreviewImageExt(ext) {
		if fileSize > maxImagePreviewBytes {
			st.mu.Lock()
			if st.previewGen == gen {
				st.previewKind = previewKindError
				st.previewError = fmt.Sprintf("Image too large to preview (%s)", formatCompactSize(fileSize))
				st.previewMeta = formatCompactSize(fileSize)
				st.previewLoading = false
				st.previewBinary = false
				st.previewMarkdown = false
				st.previewPages = nil
				st.previewTexturesDirty = true
			}
			st.mu.Unlock()
			if onUpdate != nil {
				onUpdate()
			}
			return
		}
		f, err := os.Open(path)
		if err != nil {
			st.mu.Lock()
			if st.previewGen == gen {
				st.previewKind = previewKindError
				st.previewError = err.Error()
				st.previewLoading = false
				st.previewPages = nil
				st.previewTexturesDirty = true
			}
			st.mu.Unlock()
			if onUpdate != nil {
				onUpdate()
			}
			return
		}
		img, _, decErr := image.Decode(f)
		_ = f.Close()
		st.mu.Lock()
		if st.previewGen == gen {
			st.previewBinary = false
			st.previewMarkdown = false
			st.previewLoading = false
			st.previewContent = ""
			if decErr != nil {
				st.previewKind = previewKindError
				st.previewError = decErr.Error()
				st.previewMeta = formatCompactSize(fileSize)
				st.previewPages = nil
			} else {
				b := img.Bounds()
				st.previewKind = previewKindImage
				st.previewError = ""
				st.previewMeta = fmt.Sprintf("%d×%d · %s", b.Dx(), b.Dy(), formatCompactSize(fileSize))
				st.previewPages = []image.Image{img}
			}
			st.previewTexturesDirty = true
		}
		st.mu.Unlock()
		if onUpdate != nil {
			onUpdate()
		}
		return
	}

	// 2. PDF files: render pages asynchronously so UI never stalls.
	if ext == ".pdf" {
		st.mu.Lock()
		if st.previewGen == gen {
			st.previewKind = previewKindPDF
			st.previewBinary = false
			st.previewMarkdown = false
			st.previewContent = ""
			st.previewError = ""
			st.previewLoading = true
			if !preserveScroll || !samePath {
				st.previewPages = nil
				st.previewTexturesDirty = true
				st.previewMeta = formatCompactSize(fileSize)
			}
		}
		st.mu.Unlock()
		if onUpdate != nil {
			onUpdate()
		}
		go func(targetPath string, expectedGen uint64, size int64) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			pages, err := renderer(ctx, targetPath, maxPDFPreviewPages)
			st.mu.Lock()
			if st.previewGen != expectedGen {
				st.mu.Unlock()
				return
			}
			st.previewLoading = false
			if err != nil || len(pages) == 0 {
				st.previewKind = previewKindError
				if err != nil {
					st.previewError = err.Error()
				} else {
					st.previewError = "PDF has no renderable pages"
				}
				st.previewPages = nil
				st.previewMeta = formatCompactSize(size)
				st.previewTexturesDirty = true
			} else {
				st.previewKind = previewKindPDF
				st.previewError = ""
				st.previewPages = pages
				st.previewMeta = fmt.Sprintf("%dp · %s", len(pages), formatCompactSize(size))
				st.previewTexturesDirty = true
			}
			st.mu.Unlock()
			if onUpdate != nil {
				onUpdate()
			}
		}(path, gen, fileSize)
		return
	}

	// 3. Text / Markdown / binary files.
	f, err := os.Open(path)
	if err != nil {
		st.mu.Lock()
		if st.previewGen == gen {
			st.previewKind = previewKindError
			st.previewError = err.Error()
			st.previewContent = err.Error()
			st.previewLoading = false
			st.previewBinary = false
			st.previewMarkdown = false
			st.previewPages = nil
			st.previewTexturesDirty = true
		}
		st.mu.Unlock()
		if onUpdate != nil {
			onUpdate()
		}
		return
	}
	buf := make([]byte, maxPreviewBytes+1)
	n, _ := f.Read(buf)
	_ = f.Close()
	data := buf[:n]
	truncated := len(data) > maxPreviewBytes
	if truncated {
		data = data[:maxPreviewBytes]
	}

	st.mu.Lock()
	if st.previewGen == gen {
		st.previewLoading = false
		st.previewError = ""
		st.previewPages = nil
		st.previewTexturesDirty = true
		st.previewMeta = formatCompactSize(fileSize)
		if bytes.IndexByte(data, 0) >= 0 {
			st.previewKind = previewKindBinary
			st.previewBinary = true
			st.previewMarkdown = false
			st.previewContent = ""
		} else {
			textVal := string(data)
			if truncated {
				textVal += "\n\n… (truncated)"
			}
			st.previewBinary = false
			st.previewMarkdown = ext == ".md" || ext == ".markdown"
			if st.previewMarkdown {
				st.previewKind = previewKindMarkdown
			} else {
				st.previewKind = previewKindText
			}
			st.previewContent = textVal
		}
	}
	st.mu.Unlock()
	if onUpdate != nil {
		onUpdate()
	}
}

func (st *rightFilesState) loadRemotePreview(sess *goclient.Session, targetPath string, preserveScroll bool, onUpdate func()) {
	ext := strings.ToLower(posixpath.Ext(targetPath))
	if ext == "" {
		ext = strings.ToLower(filepath.Ext(targetPath))
	}

	st.mu.Lock()
	samePath := st.previewPath == targetPath
	st.previewPath = targetPath
	st.previewName = baseBrowserPath(targetPath)
	if !preserveScroll || !samePath {
		st.previewZoom = 1.0
		st.previewScroll = 0
		st.previewScrollX = 0
		st.previewPages = nil
		st.previewContent = ""
		st.previewError = ""
		st.previewMeta = ""
		st.previewTexturesDirty = true
	} else if st.previewZoom <= 0 {
		st.previewZoom = 1.0
	}
	st.previewLoading = true
	st.previewGen++
	gen := st.previewGen
	renderer := st.pdfRenderer
	if renderer == nil {
		renderer = defaultRenderPDFPages
	}
	st.mu.Unlock()
	if onUpdate != nil {
		onUpdate()
	}

	go func() {
		setErr := func(msg, meta string) {
			st.mu.Lock()
			if st.previewGen == gen {
				st.previewKind = previewKindError
				st.previewError = msg
				st.previewContent = msg
				st.previewMeta = meta
				st.previewLoading = false
				st.previewBinary = false
				st.previewMarkdown = false
				st.previewPages = nil
				st.previewTexturesDirty = true
			}
			st.mu.Unlock()
			if onUpdate != nil {
				onUpdate()
			}
		}

		info, statErr := statFileFromSession(sess, targetPath, true)
		if statErr != nil {
			setErr(statErr.Error(), "")
			return
		}
		st.mu.Lock()
		if st.previewGen != gen {
			st.mu.Unlock()
			return
		}
		st.previewModTime = info.ModTime
		st.previewSize = info.Size
		st.previewHash = info.Hash
		st.previewHasHash = info.HasHash
		st.mu.Unlock()

		// 1. Image files.
		if isPreviewImageExt(ext) {
			if info.Size > maxImagePreviewBytes {
				setErr(fmt.Sprintf("Image too large to preview (%s)", formatCompactSize(info.Size)), formatCompactSize(info.Size))
				return
			}
			data, fileSize, _, _, err := readFileBytesFromSession(sess, targetPath, maxImagePreviewBytes)
			if err != nil {
				setErr(err.Error(), formatCompactSize(info.Size))
				return
			}
			img, _, decErr := image.Decode(bytes.NewReader(data))
			st.mu.Lock()
			if st.previewGen == gen {
				st.previewBinary = false
				st.previewMarkdown = false
				st.previewLoading = false
				st.previewContent = ""
				if decErr != nil {
					st.previewKind = previewKindError
					st.previewError = decErr.Error()
					st.previewMeta = formatCompactSize(fileSize)
					st.previewPages = nil
				} else {
					b := img.Bounds()
					st.previewKind = previewKindImage
					st.previewError = ""
					st.previewMeta = fmt.Sprintf("%d×%d · %s", b.Dx(), b.Dy(), formatCompactSize(fileSize))
					st.previewPages = []image.Image{img}
				}
				st.previewTexturesDirty = true
			}
			st.mu.Unlock()
			if onUpdate != nil {
				onUpdate()
			}
			return
		}

		// 2. PDF files: fetch bytes to a temporary local file and render pages.
		if ext == ".pdf" {
			if info.Size > maxImagePreviewBytes {
				setErr(fmt.Sprintf("PDF too large to preview (%s)", formatCompactSize(info.Size)), formatCompactSize(info.Size))
				return
			}
			data, fileSize, _, _, err := readFileBytesFromSession(sess, targetPath, maxImagePreviewBytes)
			if err != nil {
				setErr(err.Error(), formatCompactSize(info.Size))
				return
			}
			tmpFile, err := os.CreateTemp("", "water-remote-pdf-*.pdf")
			if err != nil {
				setErr(err.Error(), formatCompactSize(fileSize))
				return
			}
			tmpPath := tmpFile.Name()
			_, writeErr := tmpFile.Write(data)
			closeErr := tmpFile.Close()
			defer os.Remove(tmpPath)
			if writeErr != nil {
				setErr(writeErr.Error(), formatCompactSize(fileSize))
				return
			}
			if closeErr != nil {
				setErr(closeErr.Error(), formatCompactSize(fileSize))
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			pages, err := renderer(ctx, tmpPath, maxPDFPreviewPages)
			cancel()
			st.mu.Lock()
			if st.previewGen != gen {
				st.mu.Unlock()
				return
			}
			st.previewLoading = false
			if err != nil || len(pages) == 0 {
				st.previewKind = previewKindError
				if err != nil {
					st.previewError = err.Error()
				} else {
					st.previewError = "PDF has no renderable pages"
				}
				st.previewPages = nil
				st.previewMeta = formatCompactSize(fileSize)
				st.previewTexturesDirty = true
			} else {
				st.previewKind = previewKindPDF
				st.previewError = ""
				st.previewPages = pages
				st.previewMeta = fmt.Sprintf("%dp · %s", len(pages), formatCompactSize(fileSize))
				st.previewTexturesDirty = true
			}
			st.mu.Unlock()
			if onUpdate != nil {
				onUpdate()
			}
			return
		}

		// 3. Text / Markdown / binary files.
		data, fileSize, _, truncated, err := readFileBytesFromSession(sess, targetPath, maxPreviewBytes)
		if err != nil {
			setErr(err.Error(), "")
			return
		}
		st.mu.Lock()
		if st.previewGen == gen {
			st.previewLoading = false
			st.previewError = ""
			st.previewPages = nil
			st.previewTexturesDirty = true
			st.previewMeta = formatCompactSize(fileSize)
			if bytes.IndexByte(data, 0) >= 0 {
				st.previewKind = previewKindBinary
				st.previewBinary = true
				st.previewMarkdown = false
				st.previewContent = ""
			} else {
				textVal := string(data)
				if truncated {
					textVal += "\n\n… (truncated)"
				}
				st.previewBinary = false
				st.previewMarkdown = ext == ".md" || ext == ".markdown"
				if st.previewMarkdown {
					st.previewKind = previewKindMarkdown
				} else {
					st.previewKind = previewKindText
				}
				st.previewContent = textVal
			}
		}
		st.mu.Unlock()
		if onUpdate != nil {
			onUpdate()
		}
	}()
}

// checkForUpdates polls the current directory and open preview file on disk
// (or via the owning server session for remote workspaces), reloading
// automatically when artifacts are created or modified while preserving
// preview scroll position.
func (st *rightFilesState) checkForUpdates(onReload func()) bool {
	st.mu.Lock()
	sess := st.session
	curDir := st.currentDir
	showHidden := st.showHidden
	prevDigest := st.dirDigest
	prevError := st.dirError
	dirLoading := st.dirLoading
	prevPath := st.previewPath
	prevMod := st.previewModTime
	prevSize := st.previewSize
	prevHash := st.previewHash
	prevHasHash := st.previewHasHash
	previewLoading := st.previewLoading
	st.mu.Unlock()

	changed := false
	if curDir != "" && !dirLoading {
		if sess != nil {
			if entries, digest, err := readDirSnapshotFromSession(sess, curDir, showHidden); err == nil && (digest != prevDigest || prevError != "") {
				st.mu.Lock()
				if st.session == sess && st.currentDir == curDir && st.showHidden == showHidden {
					st.entries = entries
					st.dirDigest = digest
					st.dirError = ""
					changed = true
				}
				st.mu.Unlock()
			}
		} else {
			entries, digest := readDirSnapshot(curDir, showHidden)
			if digest != prevDigest || prevError != "" {
				st.mu.Lock()
				if st.session == nil && st.currentDir == curDir && st.showHidden == showHidden {
					st.entries = entries
					st.dirDigest = digest
					st.dirError = ""
					changed = true
				}
				st.mu.Unlock()
			}
		}
	}

	if prevPath != "" && !previewLoading {
		if sess != nil {
			if info, err := statFileFromSession(sess, prevPath, true); err == nil {
				fileChanged := !info.ModTime.Equal(prevMod) || info.Size != prevSize
				if !fileChanged && prevHasHash && info.HasHash && info.Hash != prevHash {
					fileChanged = true
				}
				if fileChanged {
					st.loadPreview(prevPath, true, onReload)
					changed = true
				}
			}
		} else {
			info, err := os.Stat(prevPath)
			if err == nil {
				fileChanged := !info.ModTime().Equal(prevMod) || info.Size() != prevSize
				if !fileChanged && prevHasHash && info.Size() <= maxHashCheckBytes {
					if h, ok := fileSHA256IfSmall(prevPath, info.Size()); ok && h != prevHash {
						fileChanged = true
					}
				}
				if fileChanged {
					st.loadPreview(prevPath, true, onReload)
					changed = true
				}
			}
		}
	}

	if changed && onReload != nil {
		onReload()
	}
	return changed
}

func defaultRenderPDFPages(ctx context.Context, path string, maxPages int) ([]image.Image, error) {
	if maxPages <= 0 {
		maxPages = maxPDFPreviewPages
	}
	tmpDir, err := os.MkdirTemp("", "water-pdf-preview-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	prefix := filepath.Join(tmpDir, "page")
	var lastErr error
	rendered := false

	// 1. Poppler pdftoppm (fast, crisp, multi-page).
	if bin, err := exec.LookPath("pdftoppm"); err == nil {
		cmd := exec.CommandContext(ctx, bin, "-png", "-r", "144", "-f", "1", "-l", fmt.Sprint(maxPages), path, prefix)
		if out, err := cmd.CombinedOutput(); err == nil {
			rendered = true
		} else {
			lastErr = fmt.Errorf("pdftoppm: %v (%s)", err, strings.TrimSpace(string(out)))
		}
	}

	// 2. MuPDF mutool.
	if !rendered {
		if bin, err := exec.LookPath("mutool"); err == nil {
			cmd := exec.CommandContext(ctx, bin, "draw", "-q", "-r", "144", "-F", "png", "-o", prefix+"-%03d.png", path, fmt.Sprintf("1-%d", maxPages))
			if out, err := cmd.CombinedOutput(); err == nil {
				rendered = true
			} else {
				lastErr = fmt.Errorf("mutool: %v (%s)", err, strings.TrimSpace(string(out)))
			}
		}
	}

	// 3. Ghostscript gs.
	if !rendered {
		if bin, err := exec.LookPath("gs"); err == nil {
			cmd := exec.CommandContext(ctx, bin, "-q", "-dNOPAUSE", "-dBATCH", "-sDEVICE=png16m", "-r144", "-dFirstPage=1", fmt.Sprintf("-dLastPage=%d", maxPages), "-sOutputFile="+prefix+"-%03d.png", path)
			if out, err := cmd.CombinedOutput(); err == nil {
				rendered = true
			} else {
				lastErr = fmt.Errorf("gs: %v (%s)", err, strings.TrimSpace(string(out)))
			}
		}
	}

	// 4. macOS built-in QuickLook thumbnail fallback.
	if !rendered && runtime.GOOS == "darwin" {
		if bin, err := exec.LookPath("qlmanage"); err == nil {
			cmd := exec.CommandContext(ctx, bin, "-t", "-s", "1200", "-o", tmpDir, path)
			if out, err := cmd.CombinedOutput(); err == nil {
				rendered = true
			} else {
				lastErr = fmt.Errorf("qlmanage: %v (%s)", err, strings.TrimSpace(string(out)))
			}
		}
	}

	if !rendered {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, fmt.Errorf("PDF renderer unavailable (install pdftoppm, mutool, or gs)")
	}

	matches, _ := filepath.Glob(filepath.Join(tmpDir, "*.png"))
	sort.Strings(matches)
	if len(matches) == 0 {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, fmt.Errorf("PDF rendered no pages")
	}
	if len(matches) > maxPages {
		matches = matches[:maxPages]
	}
	pages := make([]image.Image, 0, len(matches))
	for _, p := range matches {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		img, _, err := image.Decode(f)
		_ = f.Close()
		if err == nil && img != nil {
			pages = append(pages, img)
		}
	}
	if len(pages) == 0 {
		return nil, fmt.Errorf("failed to decode rendered PDF pages")
	}
	return pages, nil
}

func formatCompactSize(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1fM", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1fK", float64(n)/1024)
	default:
		return fmt.Sprintf("%dB", n)
	}
}

func (w *EbitengineWindow) handleFileEntryClick(c *WorkspaceClient, target string) {
	if target == "__set_default_pane__" {
		c.mu.RLock()
		var wsID, paneID uuid.UUID
		if c.state.ActiveWorkspace != nil {
			wsID = *c.state.ActiveWorkspace
		}
		if c.state.FocusedPane != nil {
			paneID = *c.state.FocusedPane
		}
		c.mu.RUnlock()
		if wsID != uuid.Nil && paneID != uuid.Nil {
			w.applyWorkspaceDefaultFromPane(c, wsID, paneID)
		}
		return
	}
	ctx := w.chatContextFor(c)
	st := w.ensureRightFilesForClient(c, ctx.cwd)
	if target == "__refresh__" {
		st.triggerReload(w.invalidateOutput)
		return
	}
	if target == "__toggle_hidden__" {
		st.mu.Lock()
		st.showHidden = !st.showHidden
		st.scroll = 0
		st.mu.Unlock()
		st.triggerReload(w.invalidateOutput)
		w.invalidateOutput()
		return
	}
	var found bool
	var isDir bool
	st.mu.Lock()
	sess := st.session
	for _, ent := range st.entries {
		if ent.path == target {
			found = true
			isDir = ent.isDir
			break
		}
	}
	st.mu.Unlock()
	if !found && sess == nil {
		info, err := os.Stat(target)
		if err != nil {
			return
		}
		isDir = info.IsDir()
		found = true
	}
	if !found {
		return
	}
	if isDir {
		st.mu.Lock()
		st.currentDir = target
		st.scroll = 0
		st.mu.Unlock()
		st.triggerReload(w.invalidateOutput)
		return
	}
	st.openPreviewWithNotify(target, w.invalidateOutput)
	w.setRightPanelTab("preview")
}

func (w *EbitengineWindow) handleFileUpClick(c *WorkspaceClient) {
	ctx := w.chatContextFor(c)
	st := w.ensureRightFilesForClient(c, ctx.cwd)
	st.mu.Lock()
	curDir := st.currentDir
	rootDir := st.rootDir
	st.mu.Unlock()
	if curDir == "" || rootDir == "" {
		return
	}
	// Never allow navigating above the fixed workspace root directory.
	if cleanBrowserPath(curDir) == cleanBrowserPath(rootDir) {
		return
	}
	parent := dirBrowserPath(curDir)
	if parent != "" && parent != curDir {
		if _, ok := relBrowserPath(rootDir, parent); !ok {
			parent = rootDir
		}
		st.mu.Lock()
		st.currentDir = parent
		st.scroll = 0
		st.mu.Unlock()
		st.triggerReload(w.invalidateOutput)
	}
}

func isHomeDir(dir string) bool {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	return filepath.Clean(dir) == filepath.Clean(home)
}

func workspaceNameForDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	cleaned := cleanBrowserPath(dir)
	if isHomeDir(cleaned) {
		return "~"
	}
	base := baseBrowserPath(cleaned)
	if base == "" || base == "." || base == "/" || base == string(filepath.Separator) {
		return ""
	}
	return base
}

func (w *EbitengineWindow) resolveLivePaneOSC7(c *WorkspaceClient, paneID uuid.UUID) string {
	if c == nil {
		return ""
	}
	if pane, ok := w.view(c).panes[paneID]; ok && pane.term != nil {
		pane.term.mu.RLock()
		uri := pane.term.snapshot.WorkingDirectoryURI
		pane.term.mu.RUnlock()
		if u, err := url.Parse(uri); err == nil && u.Scheme == "file" && (isPOSIXStylePath(u.Path) || filepath.IsAbs(u.Path)) {
			return cleanBrowserPath(u.Path)
		}
	}
	return ""
}

func (w *EbitengineWindow) resolvePaneCWD(c *WorkspaceClient, paneID uuid.UUID) string {
	if c == nil {
		return ""
	}
	// Prefer live OSC 7 WorkingDirectoryURI from the pane's terminal emulator.
	if live := w.resolveLivePaneOSC7(c, paneID); live != "" {
		return live
	}
	c.mu.RLock()
	state := c.state
	c.mu.RUnlock()
	if ws := activeWorkspace(state); ws != nil {
		if tab := activeTab(*ws); tab != nil {
			if cwd := findPaneCWDInPaneTree(c.cachedTabTree(state, *tab), paneID); cwd != "" {
				return cleanBrowserPath(cwd)
			}
		}
	}
	return ""
}

func (w *EbitengineWindow) tryOpenContextMenu(c *WorkspaceClient, p image.Point) bool {
	if c == nil || c.settings.visible || w.updateVisible || c.workspaceClose != nil || w.disconnectConfirm != nil {
		return false
	}
	c.layoutMu.Lock()
	defer c.layoutMu.Unlock()
	for i := len(c.hitRegions) - 1; i >= 0; i-- {
		h := c.hitRegions[i]
		if !p.In(h.Rect) {
			continue
		}
		if h.Kind == hitWorkspace {
			connID := nativeUUID(h.Label)
			isRemote := false
			for _, host := range w.hosts() {
				if host.entry.ID == connID {
					isRemote = host.entry.Kind == "remote"
					break
				}
			}
			w.chatMenu = nil
			w.contextMenu = &paneContextMenu{
				kind:        "workspace",
				pos:         p,
				connID:      connID,
				workspaceID: h.ID,
				isRemote:    isRemote,
			}
			w.invalidateOutput()
			return true
		}
		if h.Kind == hitPane {
			pane, ok := w.view(c).panes[h.ID]
			if ok && pane.term != nil {
				pane.term.mu.RLock()
				mt := pane.term.snapshot.MouseTracking
				pane.term.mu.RUnlock()
				if mt != "" && !strings.EqualFold(mt, "none") && c.currentConfig().Features.MouseReporting && !ebiten.IsKeyPressed(ebiten.KeyShift) {
					return false
				}
			}
			c.mu.RLock()
			var wsID uuid.UUID
			if c.state.ActiveWorkspace != nil {
				wsID = *c.state.ActiveWorkspace
			}
			c.mu.RUnlock()
			if wsID == uuid.Nil {
				return false
			}
			w.chatMenu = nil
			w.contextMenu = &paneContextMenu{
				kind:        "pane",
				pos:         p,
				workspaceID: wsID,
				paneID:      h.ID,
				hasDefault:  c.WorkspaceDefaultCWD(wsID) != "",
			}
			w.invalidateOutput()
			return true
		}
		break
	}
	return false
}

func (w *EbitengineWindow) applyWorkspaceDefaultFromPane(c *WorkspaceClient, wsID, paneID uuid.UUID) {
	if c == nil || wsID == uuid.Nil || paneID == uuid.Nil {
		return
	}
	liveOSC7 := w.resolveLivePaneOSC7(c, paneID)
	reported := liveOSC7
	if reported == "" {
		reported = w.resolvePaneCWD(c, paneID)
	}
	applyDir := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		dir = cleanBrowserPath(dir)
		c.SetWorkspaceDefaultCWD(wsID, dir)
		if title := workspaceNameForDir(dir); title != "" && c.session != nil {
			_ = c.session.DispatchAsync(map[string]any{
				"type":         "workspace.rename",
				"workspace_id": wsID,
				"title":        title,
			})
		}
		w.chatMu.Lock()
		rf := w.rightFiles
		w.chatMu.Unlock()
		if rf != nil {
			rf.mu.Lock()
			rf.rootDir = ""
			rf.currentDir = ""
			rf.mu.Unlock()
		}
		w.invalidateOutput()
	}
	if c.session == nil {
		applyDir(reported)
		return
	}
	go func() {
		cmd := map[string]any{"type": "pane.cwd", "pane_id": paneID}
		if reported != "" {
			cmd["cwd"] = reported
		}
		var resp struct {
			CWD string `json:"cwd"`
		}
		if err := c.session.Dispatch(cmd, &resp); err == nil && resp.CWD != "" {
			chosen := resp.CWD
			// If the server only saw the outer shell's home directory while live
			// OSC 7 already reported a specific subdirectory (e.g. ~/tmp/computer_use),
			// prefer the live OSC 7 directory.
			if liveOSC7 != "" {
				if isHomeDir(chosen) && !isHomeDir(liveOSC7) {
					chosen = liveOSC7
				} else if rel, ok := relBrowserPath(chosen, liveOSC7); ok && rel != "." {
					chosen = liveOSC7
				}
			}
			applyDir(chosen)
			return
		}
		applyDir(reported)
	}()
}

func (w *EbitengineWindow) handleContextMenuAction(c *WorkspaceClient, action string) {
	menu := w.contextMenu
	w.contextMenu = nil
	if menu == nil || c == nil {
		return
	}
	targetView := func() *WorkspaceClient {
		if menu.connID != uuid.Nil && w.multi != nil {
			if view := w.connectionView(menu.connID); view != nil {
				w.multi.ActivateConnection(menu.connID)
				return view
			}
		}
		return c
	}
	switch action {
	case "set-default-cwd":
		w.applyWorkspaceDefaultFromPane(c, menu.workspaceID, menu.paneID)
	case "clear-default-cwd":
		c.SetWorkspaceDefaultCWD(menu.workspaceID, "")
		w.chatMu.Lock()
		rf := w.rightFiles
		w.chatMu.Unlock()
		if rf != nil {
			rf.mu.Lock()
			rf.rootDir = ""
			rf.currentDir = ""
			rf.mu.Unlock()
		}
		w.invalidateOutput()
	case "ws-rename":
		view := targetView()
		w.openRename(view, "workspace", menu.workspaceID)
		w.invalidateOutput()
	case "ws-new-tab":
		view := targetView()
		if view.session != nil {
			_ = view.session.DispatchAsync(map[string]any{"type": "workspace.activate", "workspace_id": menu.workspaceID})
			cmd := view.creationCommand("tab.new")
			cmd["workspace_id"] = menu.workspaceID
			delete(cmd, "pane_id")
			if defDir := view.WorkspaceDefaultCWD(menu.workspaceID); defDir != "" {
				cmd["cwd"] = defDir
			} else {
				delete(cmd, "cwd")
			}
			_ = view.session.DispatchAsync(cmd)
		}
		w.invalidateOutput()
	case "ws-close":
		view := targetView()
		view.requestWorkspaceClose(menu.workspaceID)
		w.invalidateOutput()
	case "ws-disconnect":
		w.requestDisconnectConnection(c, menu.connID)
	}
}

func (w *EbitengineWindow) drawContextMenu(c *WorkspaceClient, dst *ebiten.Image) {
	menu := w.contextMenu
	if menu == nil {
		return
	}
	cfg := c.currentConfig()
	fg := configColor(cfg.Theme.UIForeground, 0xececef)
	chrome := configColor(cfg.Theme.ChromeBackground, 0x141416)
	muted := mixColor(chrome, fg, .48)
	danger := configColor(cfg.Theme.SidebarConnectionOfflineColor, 0xef7d83)
	menuBg := mixColor(chrome, fg, .07)
	menuBorder := mixColor(chrome, fg, .18)

	type ctxItem struct {
		action string
		label  string
		danger bool
		muted  bool
	}
	var items []ctxItem
	if menu.kind == "workspace" {
		items = []ctxItem{
			{action: "ws-rename", label: c.tr("Rename workspace")},
			{action: "ws-new-tab", label: c.tr("New tab")},
			{action: "ws-close", label: c.tr("Close workspace"), danger: true},
		}
		if menu.isRemote {
			items = append(items, ctxItem{
				action: "ws-disconnect",
				label:  c.tr("Disconnect host"),
				danger: true,
			})
		}
	} else {
		items = []ctxItem{
			{action: "set-default-cwd", label: c.tr("Set as workspace folder")},
		}
		if menu.hasDefault {
			items = append(items, ctxItem{
				action: "clear-default-cwd",
				label:  c.tr("Clear workspace folder"),
				muted:  true,
			})
		}
	}

	rowH := w.dp(26)
	padY := w.dp(4)
	menuW := w.dp(176)
	for _, it := range items {
		tw := w.measureUIText(cfg.UI.UIFontFamily, 10.5, false, it.label)
		menuW = max(menuW, tw+w.dp(28))
	}
	menuH := len(items)*rowH + 2*padY
	x0 := menu.pos.X
	if x0+menuW > w.size.X-w.dp(8) {
		x0 = max(w.dp(8), w.size.X-w.dp(8)-menuW)
	}
	y0 := menu.pos.Y
	if y0+menuH > w.size.Y-w.dp(8) {
		y0 = max(w.dp(8), w.size.Y-w.dp(8)-menuH)
	}
	box := image.Rect(x0, y0, x0+menuW, y0+menuH)
	menu.rect = box
	w.round(dst, box, w.dp(7), menuBorder)
	w.round(dst, box.Inset(1), w.dp(6), menuBg)

	for i, it := range items {
		ry := box.Min.Y + padY + i*rowH
		row := image.Rect(box.Min.X+w.dp(4), ry, box.Max.X-w.dp(4), ry+rowH)
		if w.mouse.In(row) {
			w.round(dst, row, w.dp(5), mixColor(menuBg, fg, .10))
		}
		clr := fg
		if it.danger {
			clr = danger
		} else if it.muted {
			clr = muted
		}
		w.sidebarLabel(dst, c, image.Rect(row.Min.X+w.dp(8), row.Min.Y, row.Max.X-w.dp(8), row.Max.Y), it.label, 10.5, clr, false, "left")
		w.hit(c, row, hitContextMenuAction, uuid.Nil, it.action)
	}
}

func (w *EbitengineWindow) drawRightFilesTab(c *WorkspaceClient, dst *ebiten.Image, body image.Rectangle, panelBg, fg, muted, subtle, borderClr, accent color.NRGBA) {
	c.mu.RLock()
	var wsID, focusedPane uuid.UUID
	if c.state.ActiveWorkspace != nil {
		wsID = *c.state.ActiveWorkspace
	}
	if c.state.FocusedPane != nil {
		focusedPane = *c.state.FocusedPane
	}
	c.mu.RUnlock()

	wsDefaultDir := c.WorkspaceDefaultCWD(wsID)
	if wsDefaultDir == "" {
		w.chatListRect = body
		pad := w.dp(14)
		midY := body.Min.Y + body.Dy()/2
		w.centeredLabel(dst, c, image.Rect(body.Min.X+pad, midY-w.dp(46), body.Max.X-pad, midY-w.dp(24)), c.tr("No workspace folder set"), 12.5, fg, true)
		w.centeredLabel(dst, c, image.Rect(body.Min.X+pad, midY-w.dp(20), body.Max.X-pad, midY), c.tr("Right-click a terminal pane to set its folder as default."), 10, subtle, false)
		if focusedPane != uuid.Nil {
			btnLabel := c.tr("Set as workspace folder")
			btnW := min(body.Dx()-2*pad, max(w.dp(140), w.measureUIText(c.currentConfig().UI.UIFontFamily, 10.5, true, btnLabel)+w.dp(24)))
			btnH := w.dp(28)
			bx0 := body.Min.X + (body.Dx()-btnW)/2
			by0 := midY + w.dp(12)
			btnRect := image.Rect(bx0, by0, bx0+btnW, by0+btnH)
			w.round(dst, btnRect, w.dp(6), accent)
			w.centeredLabel(dst, c, btnRect, btnLabel, 10.5, panelBg, true)
			w.hit(c, btnRect, hitFileEntry, uuid.Nil, "__set_default_pane__")
		}
		return
	}

	st := w.ensureRightFilesForClient(c, wsDefaultDir)
	st.mu.Lock()
	rootDir := st.rootDir
	curDir := st.currentDir
	entries := append([]rightFileEntry(nil), st.entries...)
	curPreviewPath := st.previewPath
	dirLoading := st.dirLoading
	dirError := st.dirError
	showHidden := st.showHidden
	st.mu.Unlock()

	// Sub-header: [..] [dir path] [Hidden] [Refresh]
	subH := w.dp(30)
	subBar := image.Rect(body.Min.X, body.Min.Y, body.Max.X, body.Min.Y+subH)
	nativeRect(dst, image.Rect(subBar.Min.X, subBar.Max.Y-1, subBar.Max.X, subBar.Max.Y), borderClr)
	pad := w.dp(10)
	btnH := w.dp(20)
	btnY := subBar.Min.Y + (subH-btnH)/2

	atRoot := rootDir != "" && cleanBrowserPath(curDir) == cleanBrowserPath(rootDir)
	upBtn := image.Rect(subBar.Min.X+pad, btnY, subBar.Min.X+pad+w.dp(26), btnY+btnH)
	if !atRoot && w.mouse.In(upBtn) {
		w.round(dst, upBtn, w.dp(5), mixColor(panelBg, fg, .08))
	}
	upClr := muted
	if atRoot {
		upClr = mixColor(panelBg, fg, .20)
	}
	w.centeredLabel(dst, c, upBtn, "..", 10.5, upClr, !atRoot)
	if !atRoot {
		w.hit(c, upBtn, hitFileUp, uuid.Nil, "up")
	}

	refLabel := c.tr("Refresh")
	refW := max(w.dp(38), w.measureUIText(c.currentConfig().UI.UIFontFamily, 10, false, refLabel)+w.dp(10))
	refBtn := image.Rect(subBar.Max.X-pad-refW, btnY, subBar.Max.X-pad, btnY+btnH)
	if w.mouse.In(refBtn) {
		w.round(dst, refBtn, w.dp(5), mixColor(panelBg, fg, .08))
	}
	w.centeredLabel(dst, c, refBtn, refLabel, 10, muted, false)
	w.hit(c, refBtn, hitFileEntry, uuid.Nil, "__refresh__")

	hiddenLabel := c.tr("Hidden")
	hiddenW := max(w.dp(38), w.measureUIText(c.currentConfig().UI.UIFontFamily, 10, showHidden, hiddenLabel)+w.dp(12))
	hiddenBtn := image.Rect(refBtn.Min.X-w.dp(4)-hiddenW, btnY, refBtn.Min.X-w.dp(4), btnY+btnH)
	hiddenClr := muted
	if showHidden {
		bgClr := mixColor(panelBg, accent, .18)
		if w.mouse.In(hiddenBtn) {
			bgClr = mixColor(panelBg, accent, .28)
		}
		w.round(dst, hiddenBtn, w.dp(5), bgClr)
		hiddenClr = accent
	} else if w.mouse.In(hiddenBtn) {
		w.round(dst, hiddenBtn, w.dp(5), mixColor(panelBg, fg, .08))
	}
	w.centeredLabel(dst, c, hiddenBtn, hiddenLabel, 10, hiddenClr, showHidden)
	w.hit(c, hiddenBtn, hitFileEntry, uuid.Nil, "__toggle_hidden__")

	dirDisplay := baseBrowserPath(curDir)
	if rel, ok := relBrowserPath(rootDir, curDir); ok && rel != "." {
		dirDisplay = baseBrowserPath(rootDir) + "/" + rel
	}
	w.sidebarLabel(dst, c, image.Rect(upBtn.Max.X+w.dp(6), subBar.Min.Y, max(upBtn.Max.X+w.dp(6), hiddenBtn.Min.X-w.dp(6)), subBar.Max.Y), dirDisplay, 10.5, fg, false, "left")

	listRect := image.Rect(body.Min.X, subBar.Max.Y, body.Max.X, body.Max.Y)
	st.listRect = listRect
	w.chatListRect = listRect
	if listRect.Empty() {
		return
	}
	var listImg *ebiten.Image
	if dst != nil {
		listImg = dst.SubImage(listRect.Intersect(dst.Bounds())).(*ebiten.Image)
	}
	if len(entries) == 0 {
		msg := c.tr("Empty directory")
		if dirLoading {
			msg = c.tr("Loading…")
		} else if dirError != "" {
			msg = dirError
		}
		w.centeredLabel(listImg, c, listRect, msg, 11, subtle, false)
		return
	}
	rowH := w.dp(26)
	totalH := len(entries)*rowH + w.dp(12)
	st.contentHeight = totalH
	maxScroll := max(0, totalH-listRect.Dy())
	st.scroll = min(max(0, st.scroll), maxScroll)

	y := listRect.Min.Y + w.dp(6) - st.scroll
	hitStart := len(c.hitRegions)
	for _, ent := range entries {
		row := image.Rect(listRect.Min.X+w.dp(6), y, listRect.Max.X-w.dp(6), y+rowH)
		if row.Max.Y >= listRect.Min.Y && row.Min.Y <= listRect.Max.Y {
			if curPreviewPath == ent.path {
				w.round(listImg, row, w.dp(6), mixColor(panelBg, fg, .10))
			} else if w.mouse.In(row) && row.Overlaps(listRect) {
				w.round(listImg, row, w.dp(6), mixColor(panelBg, fg, .05))
			}
			icon, iconClr := "·", subtle
			label := ent.name
			if ent.isDir {
				icon, iconClr = "▸", accent
				label += "/"
			}
			w.centeredLabel(listImg, c, image.Rect(row.Min.X+w.dp(4), row.Min.Y, row.Min.X+w.dp(18), row.Max.Y), icon, 10, iconClr, false)
			nameMaxX := row.Max.X - w.dp(8)
			if !ent.isDir {
				szW := w.dp(42)
				w.sidebarLabel(listImg, c, image.Rect(row.Max.X-w.dp(6)-szW, row.Min.Y, row.Max.X-w.dp(6), row.Max.Y), formatCompactSize(ent.size), 9.5, subtle, false, "right")
				nameMaxX = row.Max.X - w.dp(10) - szW
			}
			nameClr := fg
			if strings.HasPrefix(ent.name, ".") {
				nameClr = mixColor(panelBg, fg, .72)
			}
			w.sidebarLabel(listImg, c, image.Rect(row.Min.X+w.dp(20), row.Min.Y, max(row.Min.X+w.dp(20), nameMaxX), row.Max.Y), label, 11, nameClr, ent.isDir, "left")
			w.hit(c, row, hitFileEntry, uuid.Nil, ent.path)
		}
		y += rowH
	}
	for i := hitStart; i < len(c.hitRegions); i++ {
		c.hitRegions[i].Rect = c.hitRegions[i].Rect.Intersect(listRect)
	}
}

func (w *EbitengineWindow) enqueuePinch(delta float64, pos image.Point) {
	if w == nil || delta == 0 {
		return
	}
	w.pinchMu.Lock()
	w.pendingPinches = append(w.pendingPinches, previewPinchEvent{delta: delta, pos: pos})
	if len(w.pendingPinches) > 64 {
		w.pendingPinches = w.pendingPinches[len(w.pendingPinches)-64:]
	}
	w.pinchMu.Unlock()
	w.invalidateOutput()
}

func (w *EbitengineWindow) drainPinchEvents() bool {
	if w == nil {
		return false
	}
	w.pinchMu.Lock()
	if len(w.pendingPinches) == 0 {
		w.pinchMu.Unlock()
		return false
	}
	events := append([]previewPinchEvent(nil), w.pendingPinches...)
	w.pendingPinches = w.pendingPinches[:0]
	w.pinchMu.Unlock()

	if !w.isChatVisible() || w.currentRightPanelTab() != "preview" {
		return false
	}
	changed := false
	for _, ev := range events {
		if w.zoomPreviewAt(ev.pos, math.Exp(ev.delta)) {
			changed = true
		}
	}
	return changed
}

func (w *EbitengineWindow) zoomPreviewAt(p image.Point, factor float64) bool {
	if w == nil || factor <= 0 || math.IsNaN(factor) || math.IsInf(factor, 0) {
		return false
	}
	w.chatMu.Lock()
	st := w.rightFiles
	w.chatMu.Unlock()
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.previewKind != previewKindImage && st.previewKind != previewKindPDF {
		return false
	}
	viewRect := st.previewRect
	if !viewRect.Empty() && p != (image.Point{}) && !p.In(viewRect) {
		return false
	}
	oldZoom := st.previewZoom
	if oldZoom <= 0 {
		oldZoom = 1.0
	}
	newZoom := oldZoom * factor
	if newZoom < minPreviewZoom {
		newZoom = minPreviewZoom
	} else if newZoom > maxPreviewZoom {
		newZoom = maxPreviewZoom
	}
	if math.Abs(newZoom-oldZoom) < 1e-4 {
		return false
	}
	ratio := newZoom / oldZoom
	if !viewRect.Empty() {
		ax := float64(viewRect.Dx()) / 2
		ay := float64(viewRect.Dy()) / 2
		if p != (image.Point{}) && p.In(viewRect) {
			ax = float64(p.X - viewRect.Min.X)
			ay = float64(p.Y - viewRect.Min.Y)
		}
		st.previewScroll = max(0, int(math.Round((float64(st.previewScroll)+ay)*ratio-ay)))
		st.previewScrollX = max(0, int(math.Round((float64(st.previewScrollX)+ax)*ratio-ax)))
	}
	st.previewZoom = newZoom
	return true
}

func (w *EbitengineWindow) resetPreviewZoom() {
	if w == nil {
		return
	}
	w.chatMu.Lock()
	st := w.rightFiles
	w.chatMu.Unlock()
	if st == nil {
		return
	}
	st.mu.Lock()
	st.previewZoom = 1.0
	st.previewScrollX = 0
	st.mu.Unlock()
	w.invalidateOutput()
}

func (w *EbitengineWindow) drawRightPreviewTab(c *WorkspaceClient, dst *ebiten.Image, body image.Rectangle, panelBg, fg, muted, subtle, borderClr, accent color.NRGBA) {
	ctx := w.chatContextFor(c)
	st := w.ensureRightFilesForClient(c, ctx.cwd)

	st.mu.Lock()
	previewPath := st.previewPath
	previewName := st.previewName
	kind := st.previewKind
	content := st.previewContent
	meta := st.previewMeta
	errMsg := st.previewError
	loading := st.previewLoading
	isBinary := st.previewBinary
	isMarkdown := st.previewMarkdown
	zoom := st.previewZoom
	if zoom <= 0 {
		zoom = 1.0
	}
	pages := append([]image.Image(nil), st.previewPages...)
	texturesDirty := st.previewTexturesDirty
	gen := st.previewGen
	st.mu.Unlock()

	// Refresh cached GPU textures strictly on the draw thread when dst != nil.
	if dst != nil && texturesDirty {
		for _, tex := range st.previewTextures {
			if tex != nil {
				tex.Deallocate()
			}
		}
		st.previewTextures = nil
		for _, img := range pages {
			if img != nil {
				st.previewTextures = append(st.previewTextures, newUnmanagedImageFromImage(img))
			} else {
				st.previewTextures = append(st.previewTextures, nil)
			}
		}
		st.mu.Lock()
		if st.previewGen == gen {
			st.previewTexturesDirty = false
			st.previewPages = nil
		}
		st.mu.Unlock()
	}

	// Sub-header: [← Files] [filename] [zoom%] [meta]
	subH := w.dp(30)
	subBar := image.Rect(body.Min.X, body.Min.Y, body.Max.X, body.Min.Y+subH)
	nativeRect(dst, image.Rect(subBar.Min.X, subBar.Max.Y-1, subBar.Max.X, subBar.Max.Y), borderClr)
	pad := w.dp(10)
	btnH := w.dp(20)
	btnY := subBar.Min.Y + (subH-btnH)/2

	backBtn := image.Rect(subBar.Min.X+pad, btnY, subBar.Min.X+pad+w.dp(54), btnY+btnH)
	if w.mouse.In(backBtn) {
		w.round(dst, backBtn, w.dp(5), mixColor(panelBg, fg, .08))
	}
	w.centeredLabel(dst, c, backBtn, "← "+c.tr("Files"), 10, muted, false)
	w.hit(c, backBtn, hitPreviewBack, uuid.Nil, "back")

	title := previewName
	if title == "" {
		title = c.tr("Preview")
	}
	rightEdge := subBar.Max.X - pad
	if meta != "" {
		metaW := min(w.dp(120), w.measureUIText(c.currentConfig().UI.UIFontFamily, 9.5, false, meta)+w.dp(8))
		w.sidebarLabel(dst, c, image.Rect(rightEdge-metaW, subBar.Min.Y, rightEdge, subBar.Max.Y), meta, 9.5, subtle, false, "right")
		rightEdge -= metaW + w.dp(4)
	}
	if (kind == previewKindImage || kind == previewKindPDF) && math.Abs(zoom-1.0) >= 0.01 {
		zoomLabel := fmt.Sprintf("%d%%", int(math.Round(zoom*100)))
		zoomW := w.measureUIText(c.currentConfig().UI.UIFontFamily, 9.5, true, zoomLabel) + w.dp(10)
		zoomRect := image.Rect(rightEdge-zoomW, btnY, rightEdge, btnY+btnH)
		bgClr := mixColor(panelBg, accent, .18)
		if w.mouse.In(zoomRect) {
			bgClr = mixColor(panelBg, accent, .28)
		}
		w.round(dst, zoomRect, w.dp(5), bgClr)
		w.centeredLabel(dst, c, zoomRect, zoomLabel, 9.5, accent, true)
		w.hit(c, zoomRect, hitPreviewZoomReset, uuid.Nil, "zoom-reset")
		rightEdge -= zoomW + w.dp(4)
	}
	w.sidebarLabel(dst, c, image.Rect(backBtn.Max.X+w.dp(8), subBar.Min.Y, max(backBtn.Max.X+w.dp(8), rightEdge), subBar.Max.Y), title, 10.5, fg, true, "left")

	viewRect := image.Rect(body.Min.X, subBar.Max.Y, body.Max.X, body.Max.Y)
	st.mu.Lock()
	st.previewRect = viewRect
	st.mu.Unlock()
	w.chatListRect = viewRect
	if viewRect.Empty() {
		return
	}
	var viewImg *ebiten.Image
	if dst != nil {
		viewImg = dst.SubImage(viewRect.Intersect(dst.Bounds())).(*ebiten.Image)
	}
	if previewPath == "" {
		w.centeredLabel(viewImg, c, viewRect.Inset(pad), c.tr("Select a file in Files to preview it here."), 11, subtle, false)
		return
	}
	if kind == previewKindError {
		msg := errMsg
		if msg == "" {
			msg = c.tr("Binary file cannot be previewed")
		}
		w.centeredLabel(viewImg, c, viewRect.Inset(pad), msg, 10.5, muted, false)
		return
	}
	// After textures are uploaded to GPU, st.previewPages is cleared to avoid
	// retaining CPU-side image copies; derive page bounds from st.previewTextures
	// once uploaded (or from pages while textures are still dirty with dst == nil).
	var pageBounds []image.Rectangle
	if texturesDirty && dst == nil {
		pageBounds = make([]image.Rectangle, len(pages))
		for i, img := range pages {
			if img != nil {
				pageBounds[i] = img.Bounds()
			}
		}
	} else {
		pageBounds = make([]image.Rectangle, len(st.previewTextures))
		for i, tex := range st.previewTextures {
			if tex != nil {
				pageBounds[i] = tex.Bounds()
			}
		}
	}

	if kind == previewKindPDF && loading && len(pageBounds) == 0 {
		w.centeredLabel(viewImg, c, viewRect.Inset(pad), c.tr("Rendering PDF…"), 11, subtle, false)
		return
	}
	if kind == previewKindImage || kind == previewKindPDF {
		availW := max(w.dp(60), viewRect.Dx()-2*pad)
		pageGap := w.dp(12)
		pageHdrH := w.dp(18)
		showPageLabels := kind == previewKindPDF && len(pageBounds) > 1

		type pageLayout struct {
			drawW int
			drawH int
		}
		layouts := make([]pageLayout, len(pageBounds))
		totalH := pad
		maxPageW := 0
		for i, b := range pageBounds {
			if b.Empty() {
				continue
			}
			iw, ih := max(1, b.Dx()), max(1, b.Dy())
			baseScale := 1.0
			if kind == previewKindPDF || iw > availW {
				baseScale = float64(availW) / float64(iw)
			}
			effScale := baseScale * zoom
			dw := max(1, int(math.Round(float64(iw)*effScale)))
			dh := max(1, int(math.Round(float64(ih)*effScale)))
			layouts[i] = pageLayout{drawW: dw, drawH: dh}
			if dw > maxPageW {
				maxPageW = dw
			}
			if showPageLabels {
				totalH += pageHdrH
			}
			totalH += dh + pageGap
		}
		totalH += pad
		contentW := maxPageW + 2*pad
		st.mu.Lock()
		st.previewContentHeight = totalH
		st.previewContentWidth = contentW
		maxScrollY := max(0, totalH-viewRect.Dy())
		maxScrollX := max(0, contentW-viewRect.Dx())
		st.previewScroll = min(max(0, st.previewScroll), maxScrollY)
		st.previewScrollX = min(max(0, st.previewScrollX), maxScrollX)
		scrollY := st.previewScroll
		scrollX := st.previewScrollX
		st.mu.Unlock()

		y := viewRect.Min.Y + pad - scrollY
		for i, b := range pageBounds {
			if b.Empty() {
				continue
			}
			pl := layouts[i]
			if showPageLabels {
				hdrRect := image.Rect(viewRect.Min.X+pad, y, viewRect.Max.X-pad, y+pageHdrH)
				if hdrRect.Max.Y >= viewRect.Min.Y && hdrRect.Min.Y <= viewRect.Max.Y {
					w.sidebarLabel(viewImg, c, hdrRect, c.trf("Page %d / %d", i+1, len(pageBounds)), 9.5, subtle, false, "left")
				}
				y += pageHdrH
			}
			x0 := viewRect.Min.X + (viewRect.Dx()-pl.drawW)/2
			if pl.drawW+2*pad > viewRect.Dx() {
				x0 = viewRect.Min.X + pad - scrollX
			}
			pageRect := image.Rect(x0, y, x0+pl.drawW, y+pl.drawH)
			if pageRect.Max.Y >= viewRect.Min.Y && pageRect.Min.Y <= viewRect.Max.Y && viewImg != nil {
				if kind == previewKindPDF {
					nativeRect(viewImg, pageRect, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
				}
				if i < len(st.previewTextures) && st.previewTextures[i] != nil {
					tex := st.previewTextures[i]
					tb := tex.Bounds()
					op := &ebiten.DrawImageOptions{Filter: ebiten.FilterLinear}
					op.GeoM.Scale(float64(pl.drawW)/float64(max(1, tb.Dx())), float64(pl.drawH)/float64(max(1, tb.Dy())))
					op.GeoM.Translate(float64(x0), float64(y))
					viewImg.DrawImage(tex, op)
				}
			}
			y += pl.drawH + pageGap
		}
		return
	}
	if isBinary || kind == previewKindBinary {
		w.centeredLabel(viewImg, c, viewRect.Inset(pad), c.tr("Binary file cannot be previewed"), 11, subtle, false)
		return
	}

	cfg := c.currentConfig()
	if isMarkdown || kind == previewKindMarkdown {
		mdStyle := mdRenderStyle{
			uiFamily:   cfg.UI.UIFontFamily,
			monoFamily: cfg.Terminal.FontFamily,
			baseSize:   11.5,
			bodyClr:    mixColor(fg, panelBg, .06),
			boldClr:    fg,
			mutedClr:   muted,
			codeFg:     mixColor(fg, accent, .28),
			codeBg:     mixColor(panelBg, fg, .08),
			codeBorder: mixColor(panelBg, fg, .15),
			accentClr:  accent,
		}
		blocks, mdH := w.layoutMarkdown(content, mdStyle, max(w.dp(60), viewRect.Dx()-2*pad))
		st.previewContentHeight = mdH + 2*pad
		maxScroll := max(0, st.previewContentHeight-viewRect.Dy())
		st.previewScroll = min(max(0, st.previewScroll), maxScroll)
		w.drawMarkdownBlocks(viewImg, c, blocks, mdStyle, viewRect.Min.X+pad, viewRect.Max.X-pad, viewRect.Min.Y+pad-st.previewScroll)
		return
	}

	// Plain text / source code preview with monospace font & line numbers.
	var monoFace text.Face
	lineH := w.dp(16)
	if w.fonts != nil {
		fam := cfg.Terminal.FontFamily
		if fam == "" {
			fam = cfg.UI.UIFontFamily
		}
		monoFace = w.fonts.face(fam, float64(w.dp(10.5)), true, false, false)
		lineH = max(w.dp(15), int(monoFace.Metrics().HAscent+monoFace.Metrics().HDescent)+w.dp(3))
	}
	rawLines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	st.previewContentHeight = len(rawLines)*lineH + 2*pad
	maxScroll := max(0, st.previewContentHeight-viewRect.Dy())
	st.previewScroll = min(max(0, st.previewScroll), maxScroll)

	gutterW := w.dp(34)
	y := viewRect.Min.Y + pad - st.previewScroll
	codeClr := mixColor(fg, panelBg, .08)
	for i, ln := range rawLines {
		if y+lineH >= viewRect.Min.Y && y <= viewRect.Max.Y {
			w.sidebarLabel(viewImg, c, image.Rect(viewRect.Min.X+w.dp(4), y, viewRect.Min.X+gutterW, y+lineH), fmt.Sprint(i+1), 9.5, subtle, false, "right")
			if monoFace != nil && viewImg != nil && ln != "" {
				op := &text.DrawOptions{}
				op.GeoM.Translate(float64(viewRect.Min.X+gutterW+w.dp(8)), float64(y))
				op.ColorScale.ScaleWithColor(codeClr)
				text.Draw(viewImg, ln, monoFace, op)
			}
		}
		y += lineH
	}
}
