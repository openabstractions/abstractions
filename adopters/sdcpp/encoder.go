package sdcpp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openabstractions/abstraction-facade/go/supervision"
	"github.com/openabstractions/abstraction-provider-kit/go/modelplace"
	"github.com/openabstractions/abstraction-provider-kit/go/sdcpp"
	"github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
)

// convertWorkPrefix starts the name of a conversion work folder: os.MkdirTemp
// adds digits to it. Earlier versions made these in the set folder.
const convertWorkPrefix = ".oa-convert-"

// staleLeftover is the age after which a partial file or work folder is no
// running conversion's: sd-cli writes its output as it runs, and one
// conversion of this provider runs at a time.
const staleLeftover = time.Hour

// converting lets one conversion of this provider run at a time, so a start
// never removes the partial file of a conversion still writing it.
var converting sync.Mutex

// encoderCopy keeps the copy of a text encoder this package makes from the
// file its offer downloads: to is made from from by convert.
type encoderCopy struct {
	from, to reviewed.VideoModelFile
	convert  func(ctx context.Context, input, output, temp string) error
}

// encoderFolder is where the provider keeps the copies it makes.
func encoderFolder(state string) string { return filepath.Join(state, "encoders") }

// ensure returns the path of the copy. A file at placed whose size and
// SHA-256 are the copy's is taken over where it lies. Otherwise the copy in
// the provider's state folder is used when it proves, and is made from the
// file at source when it is missing or damaged. The partial file of a
// conversion that stops or does not prove is removed, and so are leftovers
// of earlier conversions (see removeLeftovers); no other file is.
func (c encoderCopy) ensure(ctx context.Context, state, placed, source string) (string, error) {
	converting.Lock()
	defer converting.Unlock()
	folder := encoderFolder(state)
	removeLeftovers(folder, c.to.Name+".partial")
	if placed != "" {
		removeLeftovers(filepath.Dir(placed), "")
	}
	if placed != "" && proves(placed, c.to, folder) {
		return placed, nil
	}
	dest := filepath.Join(folder, c.to.Name)
	if proves(dest, c.to, folder) {
		return dest, nil
	}
	if source == "" || !proves(source, c.from, folder) {
		return "", fmt.Errorf("%s is not in place yet; it is made from %s", c.to.Name, c.from.Name)
	}
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return "", err
	}
	partial := dest + ".partial"
	if err := c.convert(ctx, source, partial, folder); err != nil {
		removeOwnFile(partial)
		return "", fmt.Errorf("converting %s: %w", c.from.Name, err)
	}
	if !proves(partial, c.to, "") {
		removeOwnFile(partial)
		return "", fmt.Errorf("the converted %s is not the pinned file of %d bytes and sha256:%s", c.to.Name, c.to.Size, c.to.SHA256)
	}
	if err := os.Rename(partial, dest); err != nil {
		return "", err
	}
	return dest, nil
}

// removeLeftovers removes, directly in folder and older than staleLeftover,
// the file named partial when partial is not empty, and every entry named
// convertWorkPrefix followed by digits only. A partial that is not a plain
// file is left. A work entry that is a link or junction is removed by itself,
// never what it points at. No other name is touched.
func removeLeftovers(folder, partial string) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		isPartial := partial != "" && name == partial
		if !isPartial && !isConvertWork(name) {
			continue
		}
		path := filepath.Join(folder, name)
		info, err := os.Lstat(path)
		if err != nil || time.Since(info.ModTime()) < staleLeftover {
			continue
		}
		switch {
		case isPartial:
			removeOwnFile(path)
		case info.Mode().IsDir():
			//unchecked: a leftover that stays is tried again at the next start
			_ = os.RemoveAll(path)
		default:
			//unchecked: a leftover that stays is tried again at the next start
			_ = os.Remove(path)
		}
	}
}

// isConvertWork reports whether name is one os.MkdirTemp makes from
// convertWorkPrefix: the prefix and one or more digits.
func isConvertWork(name string) bool {
	digits, ok := strings.CutPrefix(name, convertWorkPrefix)
	if !ok || digits == "" {
		return false
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// removeOwnFile removes path when it is a plain file; a link or folder at
// that name stays.
func removeOwnFile(path string) {
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
		//unchecked: a partial that stays is removed at a later start
		_ = os.Remove(path)
	}
}

// proves reports whether path holds f by size and SHA-256. With a folder,
// a path proved once is remembered there by size and modification time, so
// a later start does not hash it again.
func proves(path string, f reviewed.VideoModelFile, folder string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != f.Size {
		return false
	}
	mark := path + "\n" + strconv.FormatInt(info.Size(), 10) + "\n" + strconv.FormatInt(info.ModTime().UnixNano(), 10)
	record := ""
	if folder != "" {
		record = filepath.Join(folder, "proved-"+f.SHA256[:16])
		if seen, err := os.ReadFile(record); err == nil && string(seen) == mark {
			return true
		}
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil || hex.EncodeToString(sum.Sum(nil)) != f.SHA256 {
		return false
	}
	if record != "" && os.MkdirAll(folder, 0o700) == nil {
		//unchecked: the record only saves a later hash
		_ = os.WriteFile(record, []byte(mark), 0o600)
	}
	return true
}

// sdCLIName is the pinned release's converter program.
func sdCLIName() string {
	if runtime.GOOS == "windows" {
		return "sd-cli.exe"
	}
	return "sd-cli"
}

// convertArgs is the one sd-cli command line a conversion runs: convert
// mode, the source file, Q8_0 and the output, all by absolute path.
func convertArgs(input, output string) []string {
	return []string{"-M", "convert", "-m", input, "--type", "q8_0", "-o", output}
}

// sdCLIConvert runs the sd-cli beside sd-server supervised: its own job
// object, a clean environment holding no GGML_, SD_, VK_, HF_ or proxy
// variable, the engine folder as working directory and the caller's
// deadline. The conversion runs until sd-cli ends or the caller cancels; its
// start and end each write a log line.
func sdCLIConvert(server string) func(ctx context.Context, input, output, temp string) error {
	return func(ctx context.Context, input, output, temp string) error {
		dir := filepath.Dir(server)
		env, err := supervision.CleanEnvironment{Temp: temp, WindowsDefaultPath: true}.Build()
		if err != nil {
			return err
		}
		for _, item := range env {
			name, _, _ := strings.Cut(item, "=")
			if sdcpp.ForbiddenEnvironment(name) {
				return fmt.Errorf("the conversion environment carries %s", name)
			}
		}
		p, err := supervision.Start(ctx, supervision.Options{Executable: filepath.Join(dir, sdCLIName()), Args: convertArgs(input, output),
			Env: env, Dir: dir, ForceTimeout: 10 * time.Second})
		if err != nil {
			return err
		}
		stop := context.AfterFunc(ctx, func() {
			//unchecked: the exit below reports the stopped conversion
			_ = p.Stop()
		})
		defer stop()
		started := time.Now()
		slog.Info("sd-cli converts a text encoder", "source", input, "file", output)
		defer func() { slog.Info("sd-cli conversion ended", "file", output, "took", time.Since(started)) }()
		code, err := p.Wait()
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return errors.Join(errors.New("the conversion was stopped"), ctx.Err())
		}
		if code != 0 {
			return fmt.Errorf("sd-cli exited with code %d", code)
		}
		return nil
	}
}

// encoderPrepare makes the set's Q8_0 text encoder ready under the
// launch's lease: a places record whose encoder proves stands; otherwise
// the copy is taken over from the set's folder or made there from the BF16
// file the offer downloads, and the set is placed again with the copy.
func encoderPrepare(state, home string, set reviewed.ModelSet) func(ctx context.Context, server string) error {
	return func(ctx context.Context, server string) error {
		places := reviewed.VideoModelPlaces(state, set)
		if where, err := reviewed.ReadPlaces(places, set); err == nil && proves(where[LTXGemmaQ8.Name], LTXGemmaQ8, encoderFolder(state)) {
			return nil
		}
		folder := filepath.Join(modelplace.ModelsRoot(home), set.Name)
		c := encoderCopy{from: LTXGemmaBF16, to: LTXGemmaQ8, convert: sdCLIConvert(server)}
		copied, err := c.ensure(ctx, state, filepath.Join(folder, LTXGemmaQ8.Name), filepath.Join(folder, LTXGemmaBF16.Name))
		if err != nil {
			return err
		}
		_, err = reviewed.PlaceVideoModels(ctx, set, []reviewed.ModelSearch{reviewed.FolderSearch(filepath.Dir(copied)), reviewed.FolderSearch(folder)}, places)
		return err
	}
}

// hostedEncoderPrepare makes the LTX-2.5 text encoder copy from the BF16
// file a recipe names, by its SHA-256 in files, and gives the copy's path
// to where. A copy already beside the set's other files is taken over.
func hostedEncoderPrepare(state, home, set string, files, where map[string]string) func(ctx context.Context, server string) error {
	return func(ctx context.Context, server string) error {
		source := files[LTXGemmaBF16.SHA256]
		if source == "" {
			return fmt.Errorf("the %s file of %s is not on this computer", LTXGemmaBF16.Name, set)
		}
		c := encoderCopy{from: LTXGemmaBF16, to: LTXGemmaQ8, convert: sdCLIConvert(server)}
		copied, err := c.ensure(ctx, state, filepath.Join(modelplace.ModelsRoot(home), set, LTXGemmaQ8.Name), source)
		if err != nil {
			return err
		}
		where[LTXGemmaQ8.Name] = copied
		return nil
	}
}
