// Package files brings a stream into a folder: whole and checked, under a plain
// name, without overwriting anything.
package files

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/YgorPerez/devq/internal/request"
)

// Damaged says that content arrived that is not the wanted one.
type Damaged struct{ Err error }

func (d Damaged) Error() string { return d.Err.Error() }

// Describe returns the file's name, size and SHA-256.
func Describe(path string) (request.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return request.File{}, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil {
		return request.File{}, err
	} else if !info.Mode().IsRegular() {
		return request.File{}, fmt.Errorf("%s is not a file", path)
	}
	hash := sha256.New()
	size, err := io.Copy(hash, f)
	if err != nil {
		return request.File{}, err
	}
	if size == 0 {
		return request.File{}, fmt.Errorf("%s is empty", path)
	}
	return request.File{Name: filepath.Base(path), SHA256: hex.EncodeToString(hash.Sum(nil)), Size: size}, nil
}

// Has says whether the folder already holds this file. Another file with its
// name is an error.
func Has(dir string, want request.File) (bool, error) {
	path := filepath.Join(dir, want.Name)
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	got, err := Describe(path)
	if err != nil {
		return false, fmt.Errorf("%s is in the way: %w", path, err)
	}
	if got.SHA256 != want.SHA256 {
		return false, fmt.Errorf("%s exists with another content and is not overwritten: choose another folder with --to", path)
	}
	return true, nil
}

// Save writes from into the folder under the file's name, once its size and
// SHA-256 are right. Until then the folder holds only a draft, which a failure
// removes.
func Save(dir string, want request.File, from io.Reader) (err error) {
	if err := request.CheckName(want.Name); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir) // nothing below can leave it
	if err != nil {
		return err
	}
	defer root.Close()
	draft := ".devq-" + rand.Text() + ".part"
	out, err := root.OpenFile(draft, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if removeErr := root.Remove(draft); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
			err = errors.Join(err, removeErr)
		}
	}()
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(out, hash), io.LimitReader(from, want.Size+1))
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != want.SHA256 {
		return Damaged{fmt.Errorf("it arrived damaged: %d bytes with SHA-256 %s, want %d with %s", size, got, want.Size, want.SHA256)}
	}
	// A link fails when the name is taken, a rename would overwrite.
	if err := root.Link(draft, want.Name); err == nil {
		return nil
	} else if errors.Is(err, fs.ErrExist) {
		_, err := Has(dir, want)
		return err
	}
	if ok, err := Has(dir, want); ok || err != nil { // a disk without links
		return err
	}
	return root.Rename(draft, want.Name)
}
