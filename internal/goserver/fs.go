package goserver

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/SurTeam/Water/internal/goprotocol"
)

const (
	defaultFSListMaxEntries = 400
	hardFSListMaxEntries    = 1000
	defaultFSReadMaxBytes   = 128 * 1024
	hardFSReadMaxBytes      = 4 * 1024 * 1024
	hardFSHashMaxBytes      = 8 * 1024 * 1024
)

type fsListEntry struct {
	Name            string `json:"name"`
	Path            string `json:"path"`
	IsDir           bool   `json:"is_dir"`
	Size            int64  `json:"size"`
	ModTimeUnixNano int64  `json:"mod_time_unix_nano"`
}

func (s *Server) fsList(ss *session, msg goprotocol.WireMessage) error {
	var p struct {
		Path       string `json:"path"`
		MaxEntries int    `json:"max_entries"`
		ShowHidden bool   `json:"show_hidden"`
	}
	if err := json.Unmarshal(msg.Params, &p); err != nil {
		return err
	}
	dir := strings.TrimSpace(p.Path)
	if dir == "" || !filepath.IsAbs(dir) {
		return errors.New("fs.list requires an absolute path")
	}
	dir = filepath.Clean(dir)
	maxEntries := p.MaxEntries
	if maxEntries <= 0 {
		maxEntries = defaultFSListMaxEntries
	}
	if maxEntries > hardFSListMaxEntries {
		maxEntries = hardFSListMaxEntries
	}
	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var dirs, files []fsListEntry
	var digestParts []string
	for _, e := range dirEntries {
		name := e.Name()
		if !p.ShowHidden && strings.HasPrefix(name, ".") {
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
		entry := fsListEntry{
			Name:            name,
			Path:            entryPath,
			IsDir:           isDir,
			Size:            sz,
			ModTimeUnixNano: modNano,
		}
		if entry.IsDir {
			dirs = append(dirs, entry)
		} else {
			files = append(files, entry)
		}
		digestParts = append(digestParts, fmt.Sprintf("%t:%s:%d:%d", entry.IsDir, name, sz, modNano))
	}
	sort.Slice(dirs, func(i, j int) bool { return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name) })
	sort.Slice(files, func(i, j int) bool { return strings.ToLower(files[i].Name) < strings.ToLower(files[j].Name) })
	sort.Strings(digestParts)
	all := append(dirs, files...)
	if len(all) > maxEntries {
		all = all[:maxEntries]
	}
	return ss.write(goprotocol.Success(msg.RequestID, map[string]any{
		"path":    dir,
		"digest":  strings.Join(digestParts, "|"),
		"entries": all,
	}))
}

func (s *Server) fsStat(ss *session, msg goprotocol.WireMessage) error {
	var p struct {
		Path         string `json:"path"`
		IncludeHash  bool   `json:"include_hash"`
		MaxHashBytes int64  `json:"max_hash_bytes"`
	}
	if err := json.Unmarshal(msg.Params, &p); err != nil {
		return err
	}
	target := strings.TrimSpace(p.Path)
	if target == "" || !filepath.IsAbs(target) {
		return errors.New("fs.stat requires an absolute path")
	}
	target = filepath.Clean(target)
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	resp := map[string]any{
		"path":               target,
		"is_dir":             info.IsDir(),
		"size":               info.Size(),
		"mod_time_unix_nano": info.ModTime().UnixNano(),
	}
	if p.IncludeHash && !info.IsDir() {
		limit := p.MaxHashBytes
		if limit <= 0 || limit > hardFSHashMaxBytes {
			limit = hardFSHashMaxBytes
		}
		if info.Size() >= 0 && info.Size() <= limit {
			if data, err := os.ReadFile(target); err == nil {
				sum := sha256.Sum256(data)
				resp["sha256"] = hex.EncodeToString(sum[:])
			}
		}
	}
	return ss.write(goprotocol.Success(msg.RequestID, resp))
}

func (s *Server) fsRead(ss *session, msg goprotocol.WireMessage) error {
	var p struct {
		Path     string `json:"path"`
		Offset   int64  `json:"offset"`
		MaxBytes int64  `json:"max_bytes"`
	}
	if err := json.Unmarshal(msg.Params, &p); err != nil {
		return err
	}
	target := strings.TrimSpace(p.Path)
	if target == "" || !filepath.IsAbs(target) {
		return errors.New("fs.read requires an absolute path")
	}
	if p.Offset < 0 {
		return errors.New("fs.read offset must be non-negative")
	}
	target = filepath.Clean(target)
	maxBytes := p.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultFSReadMaxBytes
	}
	if maxBytes > hardFSReadMaxBytes {
		maxBytes = hardFSReadMaxBytes
	}
	f, err := os.Open(target)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.IsDir() {
		return errors.New("cannot read directory")
	}
	if p.Offset > 0 {
		if _, err := f.Seek(p.Offset, io.SeekStart); err != nil {
			return err
		}
	}
	buf := make([]byte, maxBytes+1)
	n, readErr := io.ReadFull(f, buf)
	if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
		return readErr
	}
	truncated := int64(n) > maxBytes
	if truncated {
		n = int(maxBytes)
	}
	return ss.write(goprotocol.Success(msg.RequestID, map[string]any{
		"path":               target,
		"size":               info.Size(),
		"mod_time_unix_nano": info.ModTime().UnixNano(),
		"offset":             p.Offset,
		"data_base64":        base64.StdEncoding.EncodeToString(buf[:n]),
		"truncated":          truncated,
	}))
}
