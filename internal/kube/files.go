package kube

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Files are read and written with the tools of the container's image (sh,
// find, stat, cat, head, tar, rm), like kubectl cp does with tar. Paths are
// passed as arguments of the scripts, never as part of them.

// File is an entry of a directory in a container.
type File struct {
	Name     string
	Size     int64
	Modified time.Time
	Mode     fs.FileMode
}

// IsLink reports whether f is a symbolic link.
func (f File) IsLink() bool { return f.Mode&fs.ModeSymlink != 0 }

// ErrNoShell is returned when the container cannot run the file tools.
var ErrNoShell = errors.New("the container has no shell or no find and stat (a distroless image?): files cannot be read in it")

// FilePlace is a container whose files are read.
type FilePlace struct{ Namespace, Pod, Container string }

// script runs a shell script in the container, with args as $1, $2...
func (c *Client) script(ctx context.Context, p FilePlace, stdin io.Reader, stdout io.Writer, script string, args ...string) error {
	var errOut bytes.Buffer
	err := c.execute(ctx, p.Namespace, p.Pod, p.Container, append([]string{"sh", "-c", script, "sh"}, args...), stdin, stdout, &errOut)
	if err == nil {
		return nil
	}
	msg := strings.TrimSpace(errOut.String())
	if strings.Contains(err.Error(), "executable file not found") || strings.Contains(err.Error(), "no such file or directory") ||
		strings.Contains(msg, "executable file not found") || strings.Contains(msg, "find: not found") || strings.Contains(msg, "stat: not found") {
		return ErrNoShell
	}
	if msg != "" && ctx.Err() == nil {
		return errors.New(FirstLine(strings.TrimPrefix(msg, "sh: ")))
	}
	return err
}

const listScript = `cd -- "$1" && find . -maxdepth 1 ! -name . -exec stat -c '%f %s %Y %n' {} +`

var statLine = regexp.MustCompile(`^([0-9a-f]+) (\d+) (\d+) (?:\./)?(.+)$`)

// ListFiles lists a directory: directories first, then by name.
func (c *Client) ListFiles(ctx context.Context, p FilePlace, dir string) ([]File, error) {
	var out bytes.Buffer
	if err := c.script(ctx, p, nil, &out, listScript, dir); err != nil {
		return nil, err
	}
	return parseFiles(out.String()), nil
}

func parseFiles(s string) []File {
	var files []File
	for _, l := range strings.Split(s, "\n") {
		m := statLine.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		raw, _ := strconv.ParseUint(m[1], 16, 32)
		size, _ := strconv.ParseInt(m[2], 10, 64)
		sec, _ := strconv.ParseInt(m[3], 10, 64)
		files = append(files, File{Name: m[4], Size: size, Modified: time.Unix(sec, 0), Mode: unixMode(uint32(raw))})
	}
	slices.SortFunc(files, func(a, b File) int {
		if a.Mode.IsDir() != b.Mode.IsDir() {
			if a.Mode.IsDir() {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return files
}

// unixMode converts st_mode.
func unixMode(raw uint32) fs.FileMode {
	m := fs.FileMode(raw & 0o777)
	switch raw & 0o170000 {
	case 0o040000:
		m |= fs.ModeDir
	case 0o120000:
		m |= fs.ModeSymlink
	case 0o010000:
		m |= fs.ModeNamedPipe
	case 0o140000:
		m |= fs.ModeSocket
	case 0o020000:
		m |= fs.ModeDevice | fs.ModeCharDevice
	case 0o060000:
		m |= fs.ModeDevice
	}
	return m
}

// ReadFile returns the first limit bytes of a file.
func (c *Client) ReadFile(ctx context.Context, p FilePlace, file string, limit int) ([]byte, error) {
	var out bytes.Buffer
	err := c.script(ctx, p, nil, &out, `head -c "$2" < "$1"`, file, strconv.Itoa(limit))
	return out.Bytes(), err
}

// counter counts what is written through it.
type counter struct {
	w   io.Writer
	n   int64
	add func(int64)
}

func (c *counter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	if c.add != nil {
		c.add(int64(n))
	}
	return n, err
}

// Download copies a file, or a directory with all its contents, to a local
// path that must not exist yet. progress gets the bytes as they arrive. It
// returns what was left out: links and special files in directories.
func (c *Client) Download(ctx context.Context, p FilePlace, file string, dir bool, local string, progress func(int64)) (skipped []string, err error) {
	if _, err := os.Lstat(local); err == nil {
		return nil, fmt.Errorf("%s already exists", local)
	}
	if dir {
		return c.downloadDir(ctx, p, file, local, progress)
	}
	var size bytes.Buffer
	if err := c.script(ctx, p, nil, &size, `wc -c < "$1"`, file); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(local, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	out := &counter{w: f, add: progress}
	err = c.script(ctx, p, nil, out, `cat -- "$1"`, file)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	// A broken connection can look like the end of the file. A log may have
	// grown meanwhile, so more than expected is fine.
	if want, perr := strconv.ParseInt(strings.TrimSpace(size.String()), 10, 64); err == nil && perr == nil && out.n < want {
		err = fmt.Errorf("the download stopped at %d of %d bytes", out.n, want)
	}
	if err != nil {
		os.Remove(local)
	}
	return nil, err
}

func (c *Client) downloadDir(ctx context.Context, p FilePlace, dir, local string, progress func(int64)) (skipped []string, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(c.script(ctx, p, nil, &counter{w: pw, add: progress}, `cd -- "$1" && tar cf - .`, dir))
	}()
	defer pr.Close()
	if err := os.Mkdir(local, 0o700); err != nil {
		return nil, err
	}
	skipped, err = extractTar(pr, local)
	if err == nil {
		_, err = io.Copy(io.Discard, pr) // how the command ended
	}
	if err != nil {
		return skipped, fmt.Errorf("%w (what arrived is in %s)", err, local)
	}
	return skipped, nil
}

// extractTar writes the directories and regular files of an archive under
// dir. The archive comes from the container, which is not trusted: nothing
// can be written outside dir, and links are left out.
func extractTar(r io.Reader, dir string) (skipped []string, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return skipped, nil
		}
		if err != nil {
			return skipped, err
		}
		name := filepath.FromSlash(path.Clean(h.Name))
		if name == "." {
			continue
		}
		if !filepath.IsLocal(name) {
			return skipped, fmt.Errorf("the archive contains the unsafe path %q", h.Name)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o700)
		case tar.TypeReg:
			if err = root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
				break
			}
			var f *os.File
			if f, err = root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600|fs.FileMode(h.Mode)&0o100); err != nil {
				break
			}
			_, err = io.Copy(f, tr)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
		default:
			skipped = append(skipped, h.Name)
		}
		if err != nil {
			return skipped, err
		}
	}
}

// Upload copies a local file, or a directory with its contents, to a path in
// the container. A file is replaced; a directory is merged into an existing
// one.
func (c *Client) Upload(ctx context.Context, p FilePlace, local, file string, progress func(int64)) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	st, err := os.Stat(local)
	if err != nil {
		return err
	}
	if st.IsDir() {
		pr, pw := io.Pipe()
		sent := make(chan error, 1)
		go func() {
			err := writeTar(&counter{w: pw, add: progress}, local)
			pw.CloseWithError(err)
			sent <- err
		}()
		err := c.script(ctx, p, pr, io.Discard, `mkdir -p -- "$1" && cd -- "$1" && tar xf -`, file)
		pr.Close()
		// An error here only ends the input of the remote tar, which may
		// take that for the end of the archive and succeed.
		if serr := <-sent; serr != nil && !errors.Is(serr, io.ErrClosedPipe) {
			return fmt.Errorf("only a part was uploaded: %w", serr)
		}
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", local)
	}
	f, err := os.Open(local)
	if err != nil {
		return err
	}
	defer f.Close()
	var got bytes.Buffer
	err = c.script(ctx, p, io.TeeReader(f, &counter{w: io.Discard, add: progress}), &got,
		uploadScript, file, strconv.FormatInt(st.Size(), 10))
	if err != nil {
		return err
	}
	if n := strings.TrimSpace(got.String()); n != strconv.FormatInt(st.Size(), 10) {
		return fmt.Errorf("only %s of %d bytes were written", n, st.Size())
	}
	return nil
}

// uploadScript is writeScript for a file that may not exist yet. head stops by
// itself after $2 bytes: it does not depend on the end of the input getting
// there.
const uploadScript = `if ! [ -e "$1" ]; then
	head -c "$2" > "$1" || exit
	n=$(wc -c < "$1")
	if ! [ $n -eq "$2" ] 2>/dev/null; then
		rm -f -- "$1"
		echo "only $n of $2 bytes arrived: the file was not created" >&2
		exit 1
	fi
	echo "$n"
	exit
fi
` + writeScript

// writeScript replaces the content of $1 with the $2 bytes of the input. The
// bytes go to a copy first, next to the file or else in the temporary
// directory, so a broken connection leaves the file as it was. Then they are
// copied into the file itself (no mv), which keeps its owner, mode and links
// and works on a file mounted on its own. When the file's filesystem has no
// room for them, the file is not touched; when the copy into it fails anyway,
// the copy stays and the error names it.
const writeScript = `umask 077
t="$1.kscope-$$"
(: > "$t") 2>/dev/null || t=$(mktemp 2>/dev/null) || t=
if [ -z "$t" ]; then
	# no place for a copy: the caller checks the size written
	head -c "$2" > "$1" || exit
	wc -c < "$1"
	exit
fi
head -c "$2" > "$t"
n=$(wc -c < "$t")
if ! [ $n -eq "$2" ] 2>/dev/null; then
	rm -f -- "$t"
	echo "only $n of $2 bytes arrived: the file was not changed" >&2
	exit 1
fi
a=$(df -Pk -- "$1" 2>/dev/null | awk 'NR == 2 { print $4 }')
o=$(wc -c < "$1")
case $a in
'' | *[!0-9]*) ;;
*)
	if [ $((a * 1024 + o)) -lt $(($2 + 8192)) ]; then
		rm -f -- "$t"
		echo "no space left for $2 bytes: the file was not changed" >&2
		exit 1
	fi
	;;
esac
if ! cat -- "$t" > "$1"; then
	echo "the write failed and the file may be incomplete: the new content is in $t in the container" >&2
	exit 1
fi
rm -f -- "$t"
wc -c < "$1"`

// WriteFile replaces the content of an existing file, keeping its owner and
// mode.
func (c *Client) WriteFile(ctx context.Context, p FilePlace, file string, data []byte) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	var got bytes.Buffer
	size := strconv.Itoa(len(data))
	if err := c.script(ctx, p, bytes.NewReader(data), &got, writeScript, file, size); err != nil {
		return err
	}
	if n := strings.TrimSpace(got.String()); n != size {
		return fmt.Errorf("only %s of %s bytes were written", n, size)
	}
	return nil
}

func writeTar(w io.Writer, dir string) error {
	tw := tar.NewWriter(w)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return nil // links and special files stay
		}
		h, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		// Not the user's name and ids on this machine.
		h.Name, h.Uname, h.Gname, h.Uid, h.Gid = filepath.ToSlash(rel), "", "", 0, 0
		if err := tw.WriteHeader(h); err != nil || info.IsDir() {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return err
	}
	// Every file was sent: the reader may stop before the end marker.
	if err := tw.Close(); !errors.Is(err, io.ErrClosedPipe) {
		return err
	}
	return nil
}

// RemoveFile deletes a file, or a directory with its contents.
func (c *Client) RemoveFile(ctx context.Context, p FilePlace, file string) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	if path.Clean(file) == "/" {
		return errors.New("refusing to delete /")
	}
	return c.script(ctx, p, nil, io.Discard, `rm -rf -- "$1"`, file)
}

// MakeDir creates a directory.
func (c *Client) MakeDir(ctx context.Context, p FilePlace, dir string) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	return c.script(ctx, p, nil, io.Discard, `mkdir -- "$1"`, dir)
}
