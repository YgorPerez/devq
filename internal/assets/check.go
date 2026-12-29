package assets

import (
	"archive/zip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/YgorPerez/devq/internal/files"
	"github.com/YgorPerez/devq/internal/request"
)

// Recordings and logs show private titles, so these list what may go to
// GitHub, not what may not.
var (
	scripts = []string{".sh", ".ps1", ".py", ".js", ".mjs", ".cjs", ".ts"}
	// Beside scripts, in a bundle only.
	data = []string{".json", ".yaml", ".yml", ".toml", ".xml", ".md"}
)

const maxSize = 2<<30 - 1 // GitHub takes files under 2 GiB

const forbidden = "only an .apk, a script or a .zip of scripts goes there; recordings and logs never go to GitHub"

// Build is a file that Check has let through, the only kind Store uploads.
type Build struct {
	request.File
	// Contents is the SHA-256 of the file and of each entry of a bundle.
	Contents []string
	// Scripts are the names that a request can call: the file, or the entries of a bundle.
	Scripts []string
	path    string
}

// APK says whether the file is an app.
func (b Build) APK() bool { return path.Ext(strings.ToLower(b.Name)) == ".apk" }

// Check reads a file and refuses it unless it is an APK, a script or a ZIP
// file of scripts.
func Check(name string) (Build, error) {
	file, err := files.Describe(name)
	if err != nil {
		return Build{}, err
	}
	b := Build{File: file, Contents: []string{file.SHA256}, path: name}
	if err := request.CheckName(b.Name); err != nil {
		return Build{}, fmt.Errorf("rename %s: %w", name, err)
	}
	if b.Size > maxSize {
		return Build{}, fmt.Errorf("%s is too large: GitHub takes files under 2 GiB", name)
	}
	switch ext := path.Ext(strings.ToLower(b.Name)); {
	case ext == ".apk":
		err = checkAPK(name)
	case ext == ".zip":
		err = b.checkBundle()
	case slices.Contains(scripts, ext):
		var f *os.File
		if f, err = os.Open(name); err == nil {
			_, err = checkText(f)
			err = errors.Join(err, f.Close())
		}
		b.Scripts = []string{b.Name}
	default:
		err = errors.New(forbidden)
	}
	if err != nil {
		return Build{}, fmt.Errorf("%s cannot be attached: %w", name, err)
	}
	return b, nil
}

func checkAPK(name string) error {
	z, err := zip.OpenReader(name)
	if err != nil {
		return fmt.Errorf("it is not an APK: %w", err)
	}
	defer z.Close()
	if !slices.ContainsFunc(z.File, func(f *zip.File) bool { return f.Name == "AndroidManifest.xml" }) {
		return errors.New("it is not an APK: it has no AndroidManifest.xml")
	}
	return nil
}

// checkBundle adds the entries of a ZIP file of scripts.
func (b *Build) checkBundle() error {
	z, err := zip.OpenReader(b.path)
	if err != nil {
		return fmt.Errorf("it is not a ZIP file: %w", err)
	}
	defer z.Close()
	for _, f := range z.File {
		kind := strings.ToLower(path.Ext(f.Name))
		if !fs.ValidPath(strings.TrimSuffix(f.Name, "/")) || strings.ContainsAny(f.Name, `\:`) {
			return fmt.Errorf("its entry %q leaves the folder", f.Name)
		}
		if f.FileInfo().IsDir() {
			continue
		}
		if !f.Mode().IsRegular() || !slices.Contains(scripts, kind) && !slices.Contains(data, kind) {
			return fmt.Errorf("it holds %q: %s", f.Name, forbidden)
		}
		content, err := f.Open()
		var sum string
		if err == nil {
			sum, err = checkText(content)
			err = errors.Join(err, content.Close())
		}
		if err != nil {
			return fmt.Errorf("%q: %w", f.Name, err)
		}
		b.Contents = append(b.Contents, sum)
		if slices.Contains(scripts, kind) {
			b.Scripts = append(b.Scripts, f.Name)
		}
	}
	return nil
}

// checkText refuses content that is no script, whatever its name says, and returns its SHA-256.
func checkText(from io.Reader) (string, error) {
	const most = 10 << 20
	data, err := io.ReadAll(io.LimitReader(from, most+1))
	switch {
	case err != nil:
		return "", err
	case len(data) > most:
		return "", errors.New("it is too large for a script")
	case strings.ContainsRune(string(data), 0) || !utf8.Valid(data):
		return "", errors.New("it is not a text in UTF-8")
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}
