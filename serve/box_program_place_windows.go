//go:build windows

package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"

	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// boxProgramFetch has the Download service fetch a declared program's file
// by its digest and size into dest.
type boxProgramFetch func(ctx context.Context, download *registrationwire.ProgramDownload, dest string) error

// boxProgramPlacement is the record beside a placed box program: the
// SHA-256 of the declared file it was placed from, and the SHA-256 and size
// of the program itself as it was written.
type boxProgramPlacement struct {
	SHA256        string `json:"sha256"`
	ProgramSHA256 string `json:"program_sha256"`
	ProgramSize   int64  `json:"program_size"`
}

// placedBoxProgramCurrent reports whether program was placed from the
// declared file: its record names that file and the program's own digest,
// and the program has the recorded size. The program verified at placement
// is trusted; no hash runs before a start.
func placedBoxProgramCurrent(program, declared string) bool {
	info, err := os.Lstat(program)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	var placed boxProgramPlacement
	data, err := os.ReadFile(program + ".placed.json")
	return err == nil && json.Unmarshal(data, &placed) == nil && placed.SHA256 == declared &&
		len(placed.ProgramSHA256) == 64 && placed.ProgramSize == info.Size()
}

// placeDeclaredBoxProgram puts the declared box program in place when it is
// absent or was placed from another file than host_download names. It
// fetches the file, opens it once, checks its size and digest and takes the
// program from that same handle, writes it to a staged file beside program,
// renames it into place and records the declared digest with the program's
// own. It reports whether it placed the program in this call. A declaration
// with no host_download, or no fetch, places nothing.
func placeDeclaredBoxProgram(ctx context.Context, declaration *registrationwire.BoxDeclaration, localData string, fetch boxProgramFetch) (bool, error) {
	if declaration == nil || declaration.Host == nil || declaration.HostDownload == nil || fetch == nil {
		return false, nil
	}
	d := declaration.HostDownload
	if !filepath.IsAbs(localData) || !pathAgentHost(declaration.Host) {
		return false, errors.New("box: invalid declared program pin")
	}
	program := filepath.Join(localData, filepath.FromSlash(declaration.Host.Program))
	record := program + ".placed.json"
	if placedBoxProgramCurrent(program, d.SHA256) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
		return false, err
	}
	download := program + ".download"
	defer os.Remove(download)
	if err := fetch(ctx, d, download); err != nil {
		return false, fmt.Errorf("box: the program download: %w", err)
	}
	staged := program + ".staged"
	defer os.Remove(staged)
	placement, err := writeVerifiedBoxProgram(download, d, staged)
	if err != nil {
		return false, err
	}
	if err := os.Rename(staged, program); err != nil {
		return false, err
	}
	data, err := json.Marshal(placement)
	if err != nil {
		return false, err
	}
	if err := os.WriteFile(record+".staged", data, 0o600); err != nil {
		return true, err
	}
	return true, os.Rename(record+".staged", record)
}

// removePlacedBoxProgram removes a placed program the signer check refused,
// with its record.
func removePlacedBoxProgram(localData string, host *registrationwire.AgentHost) {
	program := filepath.Join(localData, filepath.FromSlash(host.Program))
	for _, name := range []string{program, program + ".placed.json"} {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			complain("box: the refused program stays:", err)
		}
	}
}

// hasBoxProgramRecord reports whether the program under localData carries
// a placement record of ours.
func hasBoxProgramRecord(localData string, host *registrationwire.AgentHost) bool {
	info, err := os.Lstat(filepath.Join(localData, filepath.FromSlash(host.Program)) + ".placed.json")
	return err == nil && info.Mode().IsRegular()
}

// writeVerifiedBoxProgram opens file once, checks its size and SHA-256
// against d and writes the program from the same handle to dest: the whole
// file when member is empty, else the regular entry member of a zip or gzip
// tar archive. Entries that are links, absolute or leave the archive are
// never taken. It answers the placement record.
func writeVerifiedBoxProgram(file string, d *registrationwire.ProgramDownload, dest string) (boxProgramPlacement, error) {
	in, err := os.Open(file)
	if err != nil {
		return boxProgramPlacement{}, err
	}
	defer in.Close()
	h := sha256.New()
	size, err := io.Copy(h, in)
	if err != nil || size != d.Size || hex.EncodeToString(h.Sum(nil)) != d.SHA256 {
		return boxProgramPlacement{}, errors.Join(errors.New("box: the downloaded file differs from the declared one"), err)
	}
	write := func(r io.Reader) (boxProgramPlacement, error) {
		n, sum, err := writeBoxProgramFrom(r, dest)
		return boxProgramPlacement{SHA256: d.SHA256, ProgramSHA256: sum, ProgramSize: n}, err
	}
	if d.Member == "" {
		return write(io.NewSectionReader(in, 0, size))
	}
	if reader, err := zip.NewReader(in, size); err == nil {
		for _, entry := range reader.File {
			if entry.Name != d.Member {
				continue
			}
			if !entry.Mode().IsRegular() || !cleanArchiveMember(entry.Name) {
				return boxProgramPlacement{}, errors.New("box: the archive's program entry is no plain file")
			}
			r, err := entry.Open()
			if err != nil {
				return boxProgramPlacement{}, err
			}
			defer r.Close()
			return write(r)
		}
		return boxProgramPlacement{}, fmt.Errorf("box: the archive holds no %s", d.Member)
	}
	unzipped, err := gzip.NewReader(io.NewSectionReader(in, 0, size))
	if err != nil {
		return boxProgramPlacement{}, errors.New("box: the declared file is neither a zip nor a gzip tar archive")
	}
	archive := tar.NewReader(unzipped)
	for {
		header, err := archive.Next()
		if err == io.EOF {
			return boxProgramPlacement{}, fmt.Errorf("box: the archive holds no %s", d.Member)
		}
		if err != nil {
			return boxProgramPlacement{}, err
		}
		if path.Clean(header.Name) != d.Member {
			continue
		}
		if header.Typeflag != tar.TypeReg || !cleanArchiveMember(header.Name) {
			return boxProgramPlacement{}, errors.New("box: the archive's program entry is no plain file")
		}
		return write(archive)
	}
}

func cleanArchiveMember(name string) bool {
	return fs.ValidPath(name) && filepath.VolumeName(name) == ""
}

// writeBoxProgramFrom writes in to dest and answers its size and SHA-256.
func writeBoxProgramFrom(in io.Reader, dest string) (int64, string, error) {
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o700)
	if err != nil {
		return 0, "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), in)
	if err != nil {
		return 0, "", errors.Join(err, out.Close())
	}
	return n, hex.EncodeToString(h.Sum(nil)), out.Close()
}

// fetchBoxProgram fetches a declared box program's file through the
// Download service of the runtime this launch names, as the person who
// turned the box on. The job waits within the launch's context.
func (l boxLaunch) fetchBoxProgram(diagnostics io.Writer) boxProgramFetch {
	return func(ctx context.Context, d *registrationwire.ProgramDownload, dest string) error {
		const command = "box open"
		machine, source, err := (serviceOptions{endpoint: l.endpoint, runtimeProgram: l.runtimeProgram}).machine(diagnostics, command, "")
		if err != nil {
			return err
		}
		f := pinnedFile{url: d.URL, sha256: d.SHA256, size: d.Size, name: path.Base(d.URL)}
		w := &waiting{ctx: ctx, signaled: ctx, stop: func() {}}
		return fetchPinned(w, command, source, machine, f, dest, "", fileProgress(diagnostics, f))
	}
}
