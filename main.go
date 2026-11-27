// Command sense-deps builds and checks the release files listed in
// assets.json.
//
//	go run . build [-pin]   fetch the sources and write dist/<tag>/<name>
//	go run . verify         download the published files and check them
//
// build checks every download against its pinned digest before it uses it.
// A copy asset must match its sha256; a repack asset is rebuilt from its
// package and must match the sha256 pinned for it, or, with -pin, has the
// digest it got written into assets.json (only where none is pinned yet).
package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"time"
)

const (
	manifestFile = "assets.json"
	cacheDir     = "cache"
	distDir      = "dist"
	mirrorBase   = "https://github.com/go-bumbu/sense-deps/releases/download/"
	userAgent    = "sense-deps"
)

type manifest struct {
	Comment  string             `json:"_comment"`
	Releases []release          `json:"releases"`
	Packages map[string]pkgSpec `json:"packages"`
	MTime    time.Time          `json:"mtime"`
}

type release struct {
	Tag    string  `json:"tag"`
	Title  string  `json:"title"`
	Notes  string  `json:"notes"`
	Assets []asset `json:"assets"`
}

type asset struct {
	Name   string  `json:"name"`
	SHA256 string  `json:"sha256,omitempty"`
	Size   int64   `json:"size,omitempty"`
	Copy   *copyOf `json:"copy,omitempty"`
	Repack *repack `json:"repack,omitempty"`
}

type copyOf struct {
	URL string `json:"url"`
}

type repack struct {
	Package string     `json:"package"`
	Root    string     `json:"root"`
	Files   []fileSpec `json:"files"`
	Links   []linkSpec `json:"links"`
	Texts   []textSpec `json:"texts"`
}

type fileSpec struct {
	From string `json:"from"`
	To   string `json:"to"`
	Mode string `json:"mode,omitempty"`
}

type linkSpec struct {
	Name   string `json:"name"`
	Target string `json:"target"`
}

type textSpec struct {
	To      string `json:"to"`
	Content string `json:"content"`
}

type pkgSpec struct {
	URL          string `json:"url"`
	SHA512Base64 string `json:"sha512_base64"`
	Size         int64  `json:"size"`
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: go run . build [-pin] | verify")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "build":
		fs := flag.NewFlagSet("build", flag.ExitOnError)
		pin := fs.Bool("pin", false, "write the digest of repack assets that have none into assets.json")
		_ = fs.Parse(os.Args[2:])
		err = build(*pin)
	case "verify":
		err = verify()
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func readManifest() (*manifest, error) {
	data, err := os.ReadFile(manifestFile)
	if err != nil {
		return nil, err
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", manifestFile, err)
	}
	return &m, nil
}

func build(pin bool) error {
	m, err := readManifest()
	if err != nil {
		return err
	}
	pinned := false
	for ri := range m.Releases {
		r := &m.Releases[ri]
		out := filepath.Join(distDir, r.Tag)
		if err := os.MkdirAll(out, 0o755); err != nil {
			return err
		}
		for ai := range r.Assets {
			a := &r.Assets[ai]
			dest := filepath.Join(out, a.Name)
			switch {
			case a.Copy != nil:
				if a.SHA256 == "" {
					return fmt.Errorf("%s: a copy asset needs its upstream sha256", a.Name)
				}
				src, err := fetch(a.Copy.URL, a.Name, sha256.New(), a.SHA256, hex.EncodeToString, a.Size)
				if err != nil {
					return err
				}
				if err := copyFile(src, dest); err != nil {
					return err
				}
			case a.Repack != nil:
				p, ok := m.Packages[a.Repack.Package]
				if !ok {
					return fmt.Errorf("%s: no package %q", a.Name, a.Repack.Package)
				}
				src, err := fetch(p.URL, path.Base(p.URL), sha512.New(), p.SHA512Base64, base64.StdEncoding.EncodeToString, p.Size)
				if err != nil {
					return err
				}
				if err := writeRepack(src, dest, a.Repack, m.MTime); err != nil {
					return fmt.Errorf("%s: %w", a.Name, err)
				}
			default:
				return fmt.Errorf("%s: neither copy nor repack", a.Name)
			}
			sum, size, err := digest(dest)
			if err != nil {
				return err
			}
			switch {
			case a.SHA256 == "" && pin:
				a.SHA256, a.Size, pinned = sum, size, true
				fmt.Printf("pinned  %s/%s %s %d\n", r.Tag, a.Name, sum, size)
			case a.SHA256 == "":
				return fmt.Errorf("%s/%s has no pinned sha256 (built %s, %d bytes); rerun with -pin", r.Tag, a.Name, sum, size)
			case a.SHA256 != sum || (a.Size != 0 && a.Size != size):
				return fmt.Errorf("%s/%s: built %s (%d bytes), pinned %s (%d bytes)", r.Tag, a.Name, sum, size, a.SHA256, a.Size)
			default:
				fmt.Printf("ok      %s/%s %s %d\n", r.Tag, a.Name, sum, size)
			}
		}
		if err := writeSums(out, r.Assets); err != nil {
			return err
		}
	}
	if pinned {
		data, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(manifestFile, append(data, '\n'), 0o644); err != nil {
			return err
		}
		fmt.Println("wrote", manifestFile)
	}
	return nil
}

// verify downloads every published asset and checks it against assets.json.
func verify() error {
	m, err := readManifest()
	if err != nil {
		return err
	}
	var failed []string
	for _, r := range m.Releases {
		for _, a := range r.Assets {
			url := mirrorBase + r.Tag + "/" + a.Name
			if a.SHA256 == "" {
				failed = append(failed, a.Name+": not pinned")
				continue
			}
			sum, size, err := download(url, io.Discard)
			switch {
			case err != nil:
				failed = append(failed, fmt.Sprintf("%s: %v", a.Name, err))
			case sum != a.SHA256 || size != a.Size:
				failed = append(failed, fmt.Sprintf("%s: got %s (%d bytes), want %s (%d bytes)", a.Name, sum, size, a.SHA256, a.Size))
			default:
				fmt.Printf("ok      %s/%s\n", r.Tag, a.Name)
			}
		}
	}
	if len(failed) > 0 {
		for _, f := range failed {
			fmt.Println("FAIL   ", f)
		}
		return fmt.Errorf("%d published files do not match", len(failed))
	}
	return nil
}

// fetch returns the cached copy of url, downloading it first when absent,
// after checking it against want (encoded with enc) and, when set, size.
func fetch(url, name string, h hash.Hash, want string, enc func([]byte) string, size int64) (string, error) {
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return "", err
	}
	file := filepath.Join(cacheDir, name)
	if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) {
		fmt.Println("fetch  ", url)
		tmp := file + ".part"
		f, err := os.Create(tmp)
		if err != nil {
			return "", err
		}
		_, _, err = download(url, f)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return "", fmt.Errorf("%s: %w", url, err)
		}
		if err := os.Rename(tmp, file); err != nil {
			return "", err
		}
	}
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", err
	}
	if got := enc(h.Sum(nil)); got != want || (size != 0 && n != size) {
		return "", fmt.Errorf("%s: got digest %s (%d bytes), want %s (%d bytes); delete %s to download it again", name, got, n, want, size, file)
	}
	return file, nil
}

// download writes url to w and returns its sha256 and size.
func download(url string, w io.Writer) (string, int64, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), resp.Body)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// writeRepack writes the tarball spec describes, taking its files out of
// the zip package src. The archive is the same bytes on every run with the
// same Go release: fixed entry order, times, owners, and gzip header.
func writeRepack(src, dest string, spec *repack, mtime time.Time) error {
	zr, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer zr.Close()
	entries := map[string]*zip.File{}
	for _, f := range zr.File {
		entries[f.Name] = f
	}
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer out.Close()
	gz, err := gzip.NewWriterLevel(out, gzip.BestCompression)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(gz)
	hdr := func(name string) *tar.Header {
		return &tar.Header{Name: spec.Root + "/" + name, ModTime: mtime, Format: tar.FormatPAX, Uname: "root", Gname: "root"}
	}
	dirs := map[string]bool{"": true}
	var names []string
	for _, f := range spec.Files {
		names = append(names, f.To)
	}
	for _, l := range spec.Links {
		names = append(names, l.Name)
	}
	for _, t := range spec.Texts {
		names = append(names, t.To)
	}
	var dirList []string
	for _, n := range names {
		for d := path.Dir(n); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
			dirList = append(dirList, d)
		}
	}
	sort.Strings(dirList)
	root := hdr("")
	root.Name, root.Typeflag, root.Mode = spec.Root+"/", tar.TypeDir, 0o755
	if err := tw.WriteHeader(root); err != nil {
		return err
	}
	for _, d := range dirList {
		h := hdr(d + "/")
		h.Typeflag, h.Mode = tar.TypeDir, 0o755
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
	}
	for _, f := range spec.Files {
		zf, ok := entries[f.From]
		if !ok {
			return fmt.Errorf("no %s in %s", f.From, filepath.Base(src))
		}
		mode := int64(0o644)
		if f.Mode != "" {
			if mode, err = strconv.ParseInt(f.Mode, 8, 64); err != nil {
				return fmt.Errorf("mode of %s: %w", f.To, err)
			}
		}
		h := hdr(f.To)
		h.Typeflag, h.Mode, h.Size = tar.TypeReg, mode, int64(zf.UncompressedSize64)
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		_, err = io.Copy(tw, rc)
		rc.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", f.From, err)
		}
	}
	for _, l := range spec.Links {
		h := hdr(l.Name)
		h.Typeflag, h.Mode, h.Linkname = tar.TypeSymlink, 0o777, l.Target
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
	}
	for _, t := range spec.Texts {
		h := hdr(t.To)
		h.Typeflag, h.Mode, h.Size = tar.TypeReg, 0o644, int64(len(t.Content))
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.WriteString(tw, t.Content); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	return out.Close()
}

func copyFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func digest(file string) (string, int64, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// writeSums writes SHA256SUMS for a release, in the format sha256sum -c reads.
func writeSums(dir string, assets []asset) error {
	var b bytes.Buffer
	for _, a := range assets {
		if a.SHA256 != "" {
			fmt.Fprintf(&b, "%s  %s\n", a.SHA256, a.Name)
		}
	}
	return os.WriteFile(filepath.Join(dir, "SHA256SUMS"), b.Bytes(), 0o644)
}
