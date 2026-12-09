// The Linux distribution is a static launcher followed by a ZIP payload.
package main

import (
	"archive/zip"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

var guiName string
var loaderName string

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "water:", err)
		os.Exit(1)
	}
}

func run() error {
	payload, err := zip.OpenReader("/proc/self/exe")
	if err != nil {
		return fmt.Errorf("open embedded Linux package: %w", err)
	}
	defer payload.Close()
	if decoded, err := hex.DecodeString(payload.Comment); err != nil || len(decoded) != 32 {
		return errors.New("invalid Linux package identifier")
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	if !filepath.IsAbs(base) {
		return errors.New("XDG_CACHE_HOME must be an absolute path")
	}
	cache := filepath.Join(base, guiName+"-portable")
	if err := os.MkdirAll(cache, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(cache)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("runtime cache must be a private directory owned by the current user: %s", cache)
	}
	// Resolve symlinks in the cache parent before embedding its absolute path.
	cache, err = filepath.EvalSymlinks(cache)
	if err != nil {
		return err
	}
	dir := filepath.Join(cache, payload.Comment)
	if _, err = os.Stat(filepath.Join(dir, ".portable")); errors.Is(err, os.ErrNotExist) {
		if err = install(payload.File, cache, dir); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	gui := filepath.Join(dir, guiName)
	return syscall.Exec(gui, append([]string{gui}, os.Args[1:]...), os.Environ())
}

func install(files []*zip.File, cache, dir string) error {
	stage, err := os.MkdirTemp(cache, ".extract-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	var executables []string
	for _, member := range files {
		if !fs.ValidPath(member.Name) || member.Name == "." || !member.Mode().IsRegular() {
			return fmt.Errorf("invalid package entry %q", member.Name)
		}
		path := filepath.Join(stage, member.Name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		if err := extract(member, path); err != nil {
			return fmt.Errorf("extract %s: %w", member.Name, err)
		}
		if !strings.Contains(member.Name, "/") && member.Mode().Perm()&0100 != 0 {
			executables = append(executables, path)
		}
	}
	if !slices.Contains(executables, filepath.Join(stage, guiName)) {
		return errors.New("Linux package is missing its GUI executable")
	}
	loader := filepath.Join(dir, "lib", loaderName)
	for _, path := range executables {
		if err := relocateInterpreter(path, loader); err != nil {
			return fmt.Errorf("relocate %s: %w", filepath.Base(path), err)
		}
	}
	if err := os.WriteFile(filepath.Join(stage, ".portable"), nil, 0600); err != nil {
		return err
	}
	if err := os.Rename(stage, dir); err != nil {
		// Another launcher may have published the same package concurrently.
		if _, ready := os.Stat(filepath.Join(dir, ".portable")); ready != nil {
			return err
		}
	}
	return nil
}

func extract(member *zip.File, path string) error {
	src, err := member.Open()
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, member.Mode().Perm()&0700)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	return errors.Join(err, dst.Close())
}

// Linux reads PT_INTERP from its file offset before mapping the ELF segments.
// Append the cache path and update that header without changing mapped bytes.
func relocateInterpreter(path, loader string) error {
	interpreter := append([]byte(loader), 0)
	if len(interpreter) > 4096 {
		return errors.New("runtime cache path exceeds Linux's interpreter path limit")
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	header := make([]byte, 64)
	if _, err = io.ReadFull(file, header); err != nil {
		return err
	}
	if string(header[:6]) != "\x7fELF\x02\x01" {
		return errors.New("expected little-endian ELF64")
	}
	order := binary.LittleEndian
	table := int64(order.Uint64(header[32:40]))
	if order.Uint16(header[54:56]) != 56 {
		return errors.New("unexpected ELF64 program header size")
	}
	var program [56]byte
	for range order.Uint16(header[56:58]) {
		if _, err = file.ReadAt(program[:], table); err != nil {
			return err
		}
		if order.Uint32(program[:4]) == 3 { // PT_INTERP
			offset, err := file.Seek(0, io.SeekEnd)
			if err != nil {
				return err
			}
			if _, err := file.Write(interpreter); err != nil {
				return err
			}
			order.PutUint64(program[8:16], uint64(offset))
			order.PutUint64(program[32:40], uint64(len(interpreter)))
			order.PutUint64(program[40:48], uint64(len(interpreter)))
			_, err = file.WriteAt(program[:], table)
			return err
		}
		table += int64(len(program))
	}
	return errors.New("package executable is missing PT_INTERP")
}
