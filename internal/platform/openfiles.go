package platform

// OpenFile is a regular file a process holds open: where it is now, and
// whether the process may write to it. The path is resolved, whatever name the
// process opened the file by, and as the volume stores it: a Mac's /var is
// /private/var, a home may be a link, and most Mac volumes take a name in any
// case. So compare its folder with one of yours as files (os.SameFile), not as
// text: filepath.EvalSymlinks follows links, but keeps the case it was given.
type OpenFile struct {
	Path  string
	Write bool
}
