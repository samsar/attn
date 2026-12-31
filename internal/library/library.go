// Package library keeps your rules, workflows and notes: markdown files in
// attn's home, a folder for each kind. The files are the truth. Nothing here is
// cached, so one added, changed or deleted by hand is read as it is.
package library

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/samsar/attn/internal/model"
)

const (
	// MaxBytes bounds a file, and MaxFiles a kind's files.
	MaxBytes = 64 << 10
	MaxFiles = 500

	ext      = model.LibraryExt
	dirMode  = 0o700
	fileMode = 0o600
	// writing is the name a file is written under before it goes in its place:
	// hidden, so it is never listed, and one a write cut short left is replaced
	// by the next.
	writing = ".attn-writing.tmp"
	// removed is the folder a removed file goes to, under its kind's.
	removed = ".removed"
	// removedLayout is the time in a removed file's name, in UTC.
	removedLayout = "20060102T150405Z"
	// maxRemovedTries bounds the names tried for a file removed in the same
	// second as others of its name.
	maxRemovedTries = 100
)

// Why the library refuses, for errors.Is: each error says it in full.
var (
	// ErrNotFound: there is no such item.
	ErrNotFound = errors.New("no such item in the library")
	// ErrChanged: the item isn't the version a write names.
	ErrChanged = errors.New("the item changed since it was read")
	// ErrExists: a write that names no version would replace an item.
	ErrExists = errors.New("the library has that item already")
	// ErrRefused: a file attn doesn't read, write or remove, or past a bound.
	ErrRefused = errors.New("attn doesn't take that file")
	// ErrInvalid: not a kind, or a name attn doesn't take.
	ErrInvalid = errors.New("no item can be called that")
)

// failure is one of those, said of the item.
type failure struct {
	is  error
	why string
}

func (f *failure) Error() string { return f.why }
func (f *failure) Unwrap() error { return f.is }

func fail(is error, format string, args ...any) error {
	return &failure{is: is, why: fmt.Sprintf(format, args...)}
}

// Library is the library in a folder of attn's home, which need not exist yet.
type Library struct {
	home, folder string
	now          func() time.Time
	// mu holds one write or removal at a time, so that none passes between
	// another's look at the version and its rename.
	mu sync.Mutex
}

// Open is the library in dir, a folder of attn's home. It touches nothing.
func Open(dir string, now func() time.Time) *Library {
	return &Library{home: filepath.Dir(dir), folder: filepath.Base(dir), now: now}
}

// Dir is the library's folder.
func (l *Library) Dir() string { return filepath.Join(l.home, l.folder) }

// fileOf is an item's file in the library.
func fileOf(kind, item string) string { return path.Join(model.LibraryFolder(kind), item+ext) }

// check fails unless kind and item can name an item.
func check(kind, item string) error {
	switch {
	case !slices.Contains(model.LibraryKinds, kind):
		return fail(ErrInvalid, "a kind is %s, not %q", strings.Join(model.LibraryKinds, ", "), kind)
	case !model.IsLibraryName(item):
		return fail(ErrInvalid, "a name is %s, not %q", model.LibraryNameRule, item)
	}
	return nil
}

// root opens the library's folder, making it first where asked. Nothing opened
// through it is outside it, whatever links there are. The error is
// fs.ErrNotExist where there is none.
func (l *Library) root(made bool) (*os.Root, error) {
	home, err := os.OpenRoot(l.home)
	if err != nil {
		return nil, fmt.Errorf("open attn's home: %w", err)
	}
	defer home.Close()
	if made {
		if err := home.MkdirAll(l.folder, dirMode); err != nil {
			return nil, fmt.Errorf("make your library: %w", err)
		}
	}
	root, err := home.OpenRoot(l.folder)
	if err != nil {
		return nil, fmt.Errorf("open your library: %w", err)
	}
	return root, nil
}

// List is every item whose name or text holds each of search's words, in any
// case; all of them for "". A file attn doesn't read is listed with the reason,
// and found by its name alone.
func (l *Library) List(search string) (model.Library, error) {
	out := model.Library{Dir: l.Dir(), Items: []model.LibraryItem{}, Search: search}
	root, err := l.root(false)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return model.Library{}, err
	}
	defer root.Close()
	words := strings.Fields(strings.ToLower(search))
	for _, kind := range model.LibraryKinds {
		items, problem, err := l.list(root, kind, words)
		if err != nil {
			return model.Library{}, err
		}
		if problem != "" {
			out.Problems = append(out.Problems, problem)
		}
		out.Items = append(out.Items, items...)
	}
	return out, nil
}

// list is the items of kind that hold words, by title, and what of its folder
// attn doesn't list.
func (l *Library) list(root *os.Root, kind string, words []string) ([]model.LibraryItem, string, error) {
	files, problem, err := entries(root, model.LibraryFolder(kind))
	if err != nil {
		return nil, "", err
	}
	if more := len(files) - MaxFiles; more > 0 {
		problem = fmt.Sprintf("%s holds %d files, and attn lists %d of a kind: %d aren't listed", model.LibraryFolder(kind), len(files), MaxFiles, more)
		files = files[:MaxFiles]
	}
	items := make([]model.LibraryItem, 0, len(files))
	for _, file := range files {
		if it, err := l.item(root, kind, file); err == nil && holds(it, words) {
			items = append(items, it.LibraryItem)
		}
	}
	slices.SortStableFunc(items, func(a, b model.LibraryItem) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)), strings.Compare(a.Name, b.Name))
	})
	return items, problem, nil
}

// entries is what is in a kind's folder, by name, but for hidden files and what
// editors leave beside the one they have open; or why attn doesn't read it.
func entries(root *os.Root, folder string) (files []string, problem string, err error) {
	if problem, err := folderProblem(root, folder); err != nil || problem != "" {
		return nil, problem, err
	}
	dir, err := root.Open(folder)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("open your library's %s: %w", folder, err)
	}
	defer dir.Close()
	files, err = dir.Readdirnames(-1)
	if err != nil {
		return nil, "", fmt.Errorf("list your library's %s: %w", folder, err)
	}
	files = slices.DeleteFunc(files, func(n string) bool {
		return strings.HasPrefix(n, ".") || strings.HasPrefix(n, "#") || strings.HasSuffix(n, "~")
	})
	slices.Sort(files)
	return files, "", nil
}

// folderProblem is why attn reads nothing in a kind's folder: "" for a folder,
// or for none yet.
func folderProblem(root *os.Root, folder string) (string, error) {
	switch info, err := root.Lstat(folder); {
	case errors.Is(err, fs.ErrNotExist):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("look at your library's %s: %w", folder, err)
	case info.IsDir():
		return "", nil
	case info.Mode()&fs.ModeSymlink != 0:
		return folder + " is a link, which attn doesn't follow", nil
	}
	return folder + " isn't a folder", nil
}

// item reads one file of kind's folder. One attn doesn't read has why as its
// problem; the error is for one that isn't there, or can't be looked at.
func (l *Library) item(root *os.Root, kind, file string) (model.LibraryText, error) {
	at := path.Join(model.LibraryFolder(kind), file)
	info, err := root.Lstat(at)
	if err != nil {
		return model.LibraryText{}, err
	}
	stem, md := strings.CutSuffix(file, ext)
	if !md {
		stem = file
	}
	it := model.LibraryText{Kind: kind, Name: stem, Title: stem, ChangedAt: info.ModTime()}
	if info.Mode().IsRegular() {
		it.Path = filepath.Join(l.Dir(), filepath.FromSlash(at))
	}
	switch why := notRead(info.Mode()); {
	case why != "":
		it.Problem = why
	case !md:
		it.Problem = "isn't a " + ext + " file"
	case !model.IsLibraryName(stem):
		it.Problem = "has a name attn doesn't take: " + model.LibraryNameRule
	default:
		it.Text, it.Problem = read(root, at, info)
	}
	if it.Problem == "" {
		it.Version = version(it.Text)
		it.Title, it.About = cmp.Or(title(it.Text), stem), about(it.Text)
	}
	return it, nil
}

// notRead says why attn doesn't read what has mode, "" for a plain file.
func notRead(mode fs.FileMode) string {
	switch {
	case mode.IsRegular():
		return ""
	case mode&fs.ModeSymlink != 0:
		return "is a link, which attn doesn't follow"
	case mode.IsDir():
		return "is a folder"
	}
	return "isn't a plain file"
}

// read is the text of the file at, which was info, or why attn doesn't read it.
func read(root *os.Root, at string, info fs.FileInfo) (text, problem string) {
	if info.Size() > MaxBytes {
		return "", tooLong(info.Size())
	}
	// Were a pipe put in its place meanwhile, opening it would wait for a writer.
	f, err := root.OpenFile(at, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", unread(err)
	}
	defer f.Close()
	switch opened, err := f.Stat(); {
	case err != nil:
		return "", unread(err)
	case !os.SameFile(info, opened):
		return "", "was replaced while attn read it"
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxBytes+1))
	switch {
	case err != nil:
		return "", unread(err)
	case len(b) > MaxBytes:
		return "", tooLong(int64(len(b)))
	case !utf8.Valid(b):
		return "", "isn't text in UTF-8"
	}
	return string(b), ""
}

func tooLong(size int64) string {
	return fmt.Sprintf("is %d KiB, and attn reads %d at most", (size+1023)>>10, MaxBytes>>10)
}

// unread says that a file can't be read, without its path.
func unread(err error) string {
	if at, ok := errors.AsType[*fs.PathError](err); ok {
		err = at.Err
	}
	return "can't be read: " + err.Error()
}

// version names a text: a hash of it.
func version(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// holds reports whether each of words is in it's kind, name or text, in any case.
func holds(it model.LibraryText, words []string) bool {
	if len(words) == 0 {
		return true
	}
	hay := strings.ToLower(it.Kind + "\n" + it.Name + "\n" + it.Text)
	return !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(hay, w) })
}

// Read is an item and its text: ErrNotFound for none, ErrRefused for a file attn
// doesn't read.
func (l *Library) Read(kind, item string) (model.LibraryText, error) {
	if err := check(kind, item); err != nil {
		return model.LibraryText{}, err
	}
	root, err := l.root(false)
	if errors.Is(err, fs.ErrNotExist) {
		return model.LibraryText{}, missing(kind, item)
	}
	if err != nil {
		return model.LibraryText{}, err
	}
	defer root.Close()
	return l.readIn(root, kind, item)
}

func (l *Library) readIn(root *os.Root, kind, item string) (model.LibraryText, error) {
	switch problem, err := folderProblem(root, model.LibraryFolder(kind)); {
	case err != nil:
		return model.LibraryText{}, err
	case problem != "":
		return model.LibraryText{}, fail(ErrRefused, "%s", problem)
	}
	switch it, err := l.item(root, kind, item+ext); {
	case errors.Is(err, fs.ErrNotExist):
		return model.LibraryText{}, missing(kind, item)
	case err != nil:
		return model.LibraryText{}, fmt.Errorf("look at the %s %s: %w", kind, item, err)
	case it.Problem != "":
		return model.LibraryText{}, fail(ErrRefused, "the %s %s %s", kind, item, it.Problem)
	default:
		return it, nil
	}
}

func missing(kind, item string) error {
	return fail(ErrNotFound, "your library has no %s %s", kind, item)
}

// Write keeps text as an item, whole or not at all. from is the version read,
// "" for a new item: ErrChanged when the item isn't it any more, ErrExists when
// a new one would replace another.
func (l *Library) Write(kind, item, text, from string) (model.LibraryItem, error) {
	if err := check(kind, item); err != nil {
		return model.LibraryItem{}, err
	}
	switch {
	case len(text) > MaxBytes:
		return model.LibraryItem{}, fail(ErrRefused, "the text %s", tooLong(int64(len(text))))
	case !utf8.ValidString(text):
		return model.LibraryItem{}, fail(ErrRefused, "the text isn't UTF-8")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	root, err := l.root(true)
	if err != nil {
		return model.LibraryItem{}, err
	}
	defer root.Close()
	if from == "" {
		err = add(root, kind, item, text)
	} else {
		err = l.replace(root, kind, item, text, from)
	}
	if err != nil {
		return model.LibraryItem{}, err
	}
	kept, err := l.readIn(root, kind, item)
	return kept.LibraryItem, err
}

// add writes a new item. Its file is linked into place, which fails rather than
// replace one put there meanwhile.
func add(root *os.Root, kind, item, text string) error {
	folder := model.LibraryFolder(kind)
	files, problem, err := entries(root, folder)
	switch {
	case err != nil:
		return err
	case problem != "":
		return fail(ErrRefused, "%s", problem)
	case len(files) >= MaxFiles && !slices.Contains(files, item+ext):
		return fail(ErrRefused, "%s holds %d files, and attn lists %d of a kind", folder, len(files), MaxFiles)
	}
	if err := root.MkdirAll(folder, dirMode); err != nil {
		return fmt.Errorf("make your library's %s: %w", folder, err)
	}
	return place(root, folder, text, func(from string) error {
		err := root.Link(from, fileOf(kind, item))
		if errors.Is(err, fs.ErrExist) {
			return fail(ErrExists, "your library has a %s %s already", kind, item)
		}
		return errors.Join(err, root.Remove(from))
	})
}

// replace writes text over the version from of an item.
func (l *Library) replace(root *os.Root, kind, item, text, from string) error {
	if err := l.unchanged(root, kind, item, from); err != nil {
		return err
	}
	return place(root, model.LibraryFolder(kind), text, func(at string) error {
		// Again, for what was saved while the new text was written.
		if err := l.unchanged(root, kind, item, from); err != nil {
			return err
		}
		return root.Rename(at, fileOf(kind, item))
	})
}

// unchanged fails unless the item is the version from.
func (l *Library) unchanged(root *os.Root, kind, item, from string) error {
	switch it, err := l.readIn(root, kind, item); {
	case errors.Is(err, ErrNotFound):
		return fail(ErrChanged, "the %s %s was removed since it was read", kind, item)
	case errors.Is(err, ErrRefused):
		return fail(ErrChanged, "the %s %s changed since it was read: %v", kind, item, err)
	case err != nil:
		return err
	case it.Version != from:
		return fail(ErrChanged, "the %s %s changed since it was read", kind, item)
	}
	return nil
}

// place writes text to a file in folder, on disk before put moves it to where it
// goes, and gone again if put fails.
func place(root *os.Root, folder, text string, put func(from string) error) error {
	at := path.Join(folder, writing)
	err := write(root, at, text)
	if err == nil {
		err = put(at)
	}
	if err == nil {
		return nil
	}
	if gone := root.Remove(at); gone != nil && !errors.Is(gone, fs.ErrNotExist) {
		err = errors.Join(err, gone)
	}
	if _, said := errors.AsType[*failure](err); said {
		return err
	}
	return fmt.Errorf("write to your library: %w", err)
}

func write(root *os.Root, at, text string) error {
	if err := root.Remove(at); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := root.OpenFile(at, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// Remove moves an item's file to the folder of removed ones, under a name of its
// own, and returns where it is. from is the version read, "" to remove whatever
// is there, as for a file attn doesn't read.
func (l *Library) Remove(kind, item, from string) (string, error) {
	if err := check(kind, item); err != nil {
		return "", err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	root, err := l.root(false)
	if errors.Is(err, fs.ErrNotExist) {
		return "", missing(kind, item)
	}
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := l.removable(root, kind, item, from); err != nil {
		return "", err
	}
	to, err := l.aside(root, kind, item)
	if err != nil {
		return "", fmt.Errorf("remove the %s %s: %w", kind, item, err)
	}
	return filepath.Join(l.Dir(), filepath.FromSlash(to)), nil
}

// removable fails unless the item is a file, and the version from where one is
// given.
func (l *Library) removable(root *os.Root, kind, item, from string) error {
	if from != "" {
		return l.unchanged(root, kind, item, from)
	}
	switch problem, err := folderProblem(root, model.LibraryFolder(kind)); {
	case err != nil:
		return err
	case problem != "":
		return fail(ErrRefused, "%s", problem)
	}
	switch info, err := root.Lstat(fileOf(kind, item)); {
	case errors.Is(err, fs.ErrNotExist):
		return missing(kind, item)
	case err != nil:
		return fmt.Errorf("look at the %s %s: %w", kind, item, err)
	case info.IsDir():
		return fail(ErrRefused, "the %s %s is a folder", kind, item)
	}
	return nil
}

// aside moves an item's file to a name no removed one has. An empty file takes
// the name first, so the rename replaces that and nothing else.
func (l *Library) aside(root *os.Root, kind, item string) (string, error) {
	folder := path.Join(removed, model.LibraryFolder(kind))
	if err := root.MkdirAll(folder, dirMode); err != nil {
		return "", err
	}
	stem := path.Join(folder, item+"-"+l.now().UTC().Format(removedLayout))
	for try := range maxRemovedTries {
		to := stem + ext
		if try > 0 {
			to = fmt.Sprintf("%s-%d%s", stem, try+1, ext)
		}
		f, err := root.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if err := errors.Join(f.Close(), root.Rename(fileOf(kind, item), to)); err != nil {
			return "", errors.Join(err, root.Remove(to))
		}
		return to, nil
	}
	return "", fmt.Errorf("%s holds %d of that name from this second", folder, maxRemovedTries)
}
