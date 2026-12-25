// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

// The JobFiles port: the files of the jobs (docs/ebpf.md, "Upload of the
// per-job files"). A job VM writes them with an address that the controller
// makes; the VM has no other right on the store. The controller reads them
// and writes its own records next to them.
//
// The other stores do not fit: a StateStore keeps small values and gives no
// address, and a CacheBucket has no read of the data, no create of the
// controller and no size limit in an address.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// KindJobFiles is the component kind of the store of the job files. The name
// of a component is the scheme of its address, and its factory is a
// JobFilesFactory.
const KindJobFiles Kind = "jobfiles"

// Errors of a JobFiles. The core checks them with errors.Is. An error that is
// none of them can go away: one more try can help.
var (
	ErrFileNotFound = errors.New("no such object")
	ErrFileExists   = errors.New("the object exists")
	ErrFileTooLarge = errors.New("the object is too large")
	// ErrFileRefused: the store refused the call, and it will refuse it again.
	ErrFileRefused = errors.New("the store refused the call")
	// ErrFileDenied: the controller has no permission. Such an error is also
	// ErrFileRefused.
	ErrFileDenied = errors.New("permission denied")
)

// MaxFileTTL is the longest life of an address.
const MaxFileTTL = 7 * 24 * time.Hour

// FileGrant is what an address allows.
type FileGrant struct {
	// Name is one object. For an upload it can also be a folder with "/" at
	// its end: then the address creates objects in this folder only.
	Name string
	// MaxBytes is the largest object of an upload. An upload needs it. A
	// download has no limit.
	MaxBytes int64
	// ContentType, when it is not empty, is the only type of an upload. A VM
	// image of version 1.3.0 or older sends no type field: do not set it for
	// such a VM.
	ContentType string
	TTL         time.Duration
}

// FileAddress is a limited address. It is a credential: do not log it.
//
// An upload is a POST to URL as multipart/form-data: all Fields, then the
// field "key" with the object name, then the field "file". A download is a GET
// of URL. Both send Headers. The JSON form goes to the VM metadata: a VM of
// version 1.3.0 reads url, prefix, max_bytes, expires and fields.
type FileAddress struct {
	URL string `json:"url"`
	// KeyPrefix is the folder of the grant, and Key is its object. An upload
	// has one of them.
	KeyPrefix string            `json:"prefix,omitempty"`
	Key       string            `json:"key,omitempty"`
	MaxBytes  int64             `json:"max_bytes,omitempty"`
	Expires   int64             `json:"expires"` // Unix seconds
	Fields    map[string]string `json:"fields,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
}

// JobFiles is one bucket (or folder) of job files. An object name has no "/"
// at its start.
type JobFiles interface {
	// Open reads an object. The caller closes it.
	Open(ctx context.Context, name string) (io.ReadCloser, error)
	// Create writes an object only when the name is free, else ErrFileExists.
	Create(ctx context.Context, name, contentType string, body []byte) error
	// Delete removes an object. A missing object is not an error.
	Delete(ctx context.Context, name string) error
	// UploadAddress and DownloadAddress make an address for a holder with no
	// other right. An address never gives the right to list, and an upload
	// address never gives the right to read or to replace an object.
	UploadAddress(ctx context.Context, g FileGrant) (FileAddress, error)
	DownloadAddress(ctx context.Context, g FileGrant) (FileAddress, error)
}

// JobFile is one object of a list.
type JobFile struct {
	Name    string
	Updated time.Time
}

// JobFileLister is an optional part of a JobFiles. ListFolders returns the
// objects FOLDER/X/FILE, for each X with no "/" in it. A nested name is not a
// result: a VM can write each name in its own folder. fn false ends the list.
// The controller can have the right to read objects but not to list them.
type JobFileLister interface {
	ListFolders(ctx context.Context, folder, file string, fn func(JobFile) bool) error
}

// FileAccess is what the controller does with the store. A backend asks for
// the smallest right of its cloud that is enough.
type FileAccess int

const (
	FilesRead  FileAccess = iota // Open and ListFolders
	FilesWrite                   // all methods
)

// JobFilesConfig is the configuration of a store.
type JobFilesConfig struct {
	Access FileAccess
	// Signer is the account that signs the addresses, when the store needs one.
	Signer string
	// Timeout limits one call; 0: 60 s.
	Timeout time.Duration
	// Client makes the authorized HTTP client; nil: the backend makes it.
	Client func(ctx context.Context) (*http.Client, error)
}

// JobFilesFactory opens a bucket.
type JobFilesFactory func(ctx context.Context, bucket string, c JobFilesConfig) (JobFiles, error)

// FileLocation is the place of the job files: SCHEME://BUCKET/PREFIX.
type FileLocation struct {
	Scheme, Bucket string
	Prefix         string // no "/" at its ends; "": the full bucket
}

var fileLocationRE = regexp.MustCompile(`^([a-z][a-z0-9]{0,15})://([a-z0-9._-]{1,222})(?:/([A-Za-z0-9._/-]{0,512}))?$`)

// ParseFileLocation reads SCHEME://BUCKET/PREFIX. A web address is not a
// location.
func ParseFileLocation(u string) (FileLocation, bool) {
	m := fileLocationRE.FindStringSubmatch(u)
	if m == nil || m[1] == "http" || m[1] == "https" || strings.Contains(u, "..") {
		return FileLocation{}, false
	}
	return FileLocation{Scheme: m[1], Bucket: m[2], Prefix: strings.Trim(m[3], "/")}, true
}

// Object returns the URL of an object of the bucket.
func (l FileLocation) Object(name string) string { return l.Scheme + "://" + l.Bucket + "/" + name }

// Name returns the object name of a URL of the bucket.
func (l FileLocation) Name(u string) (string, error) {
	name, ok := strings.CutPrefix(u, l.Object(""))
	if !ok || name == "" {
		return "", fmt.Errorf("%q is not an object of %s", u, l.Object(""))
	}
	return name, nil
}

// OpenJobFiles opens the store of a location with the registered backends.
func OpenJobFiles(ctx context.Context, l FileLocation, c JobFilesConfig) (JobFiles, error) {
	f, err := Lookup(KindJobFiles, l.Scheme)
	if err != nil {
		return nil, err
	}
	if c.Timeout <= 0 {
		c.Timeout = time.Minute
	}
	return f.(JobFilesFactory)(ctx, l.Bucket, c)
}

// ReadJobFile returns an object of at most max bytes.
func ReadJobFile(ctx context.Context, f JobFiles, name string, max int64) ([]byte, error) {
	r, err := f.Open(ctx, name)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err == nil && int64(len(b)) > max {
		return nil, fmt.Errorf("more than %d bytes: %w", max, ErrFileTooLarge)
	}
	return b, err
}

var fileNameRE = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)

// CheckFileName checks an object name.
func CheckFileName(name string) error {
	if len(name) > 1024 || !fileNameRE.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("%w: bad object name %.80q", ErrFileRefused, name)
	}
	return nil
}

// CheckFileGrant checks a grant. Each backend calls it first: a grant never
// covers the full bucket.
func CheckFileGrant(g FileGrant, upload bool) error {
	name := g.Name
	if upload {
		name = strings.TrimSuffix(name, "/")
	}
	if err := CheckFileName(name); err != nil {
		return err
	}
	switch {
	case g.TTL <= 0 || g.TTL > MaxFileTTL:
		return fmt.Errorf("%w: the life of an address must be more than 0 and at most 7 days", ErrFileRefused)
	case upload && g.MaxBytes <= 0:
		return fmt.Errorf("%w: an upload needs a size limit", ErrFileRefused)
	}
	return nil
}
