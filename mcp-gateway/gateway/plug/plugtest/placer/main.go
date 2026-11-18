//go:build linux

// Command placer runs as root for one Linux test run. It makes a folder
// below /var/cache that root alone can change, admits test connections from
// one user, writes the files they send there as root's, and removes the
// folder when its standard input closes or it is told to stop.
package main

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/plugtest/internal/placewire"
)

const cacheFolder = "/var/cache"

type placer struct {
	root   string
	mu     sync.Mutex
	held   map[[sha256.Size]byte]string
	made   map[string]bool
	placed map[string]bool
	serial int
}

func main() {
	uid := flag.Int("uid", -1, "the user whose tests may place files")
	flag.Parse()
	log.SetFlags(0)
	log.SetPrefix("placer: ")
	if os.Geteuid() != 0 {
		log.Fatal("runs as root")
	}
	if *uid <= 0 {
		log.Fatal("-uid names the tests' ordinary user")
	}
	if err := trustedpath.CheckFolderWithin(cacheFolder, trustedpath.MachineOwners()); err != nil {
		log.Fatalf("%s is not root's alone: %v", cacheFolder, err)
	}
	var token [8]byte
	if _, err := rand.Read(token[:]); err != nil {
		log.Fatal(err)
	}
	syscall.Umask(0o022)
	root := filepath.Join(cacheFolder, "oa-fixtures-"+hex.EncodeToString(token[:]))
	if err := os.Mkdir(root, 0o755); err != nil {
		log.Fatal(err)
	}
	p := &placer{root: root, held: map[[sha256.Size]byte]string{}, made: map[string]bool{}, placed: map[string]bool{}}
	err := p.run(*uid)
	if rmErr := os.RemoveAll(root); rmErr != nil {
		log.Print(rmErr)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func (p *placer) run(uid int) error {
	if err := trustedpath.CheckFolderWithin(p.root, trustedpath.MachineOwners()); err != nil {
		return err
	}
	endpoint := filepath.Join(p.root, "placer.ipc")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: endpoint, Net: "unix"})
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.Chown(endpoint, uid, -1); err != nil {
		return err
	}
	if err := os.Chmod(endpoint, 0o600); err != nil {
		return err
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		io.Copy(io.Discard, os.Stdin)
		stop <- syscall.SIGHUP
	}()
	go func() {
		<-stop
		listener.Close()
	}()
	fmt.Println(endpoint)
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go p.serve(conn, uid)
	}
}

func peerUID(conn *net.UnixConn) (int, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return -1, err
	}
	var cred *syscall.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return -1, err
	}
	if credErr != nil {
		return -1, credErr
	}
	return int(cred.Uid), nil
}

func (p *placer) serve(conn *net.UnixConn, uid int) {
	defer conn.Close()
	peer, err := peerUID(conn)
	if err != nil || peer != uid {
		log.Printf("refused a connection from uid %d: %v", peer, err)
		return
	}
	in := gob.NewDecoder(bufio.NewReader(conn))
	out := gob.NewEncoder(conn)
	folder, err := p.place(in, out)
	answer := placewire.Placed{Folder: folder}
	if err != nil {
		answer = placewire.Placed{Err: err.Error()}
	}
	if err := out.Encode(answer); err != nil {
		log.Print(err)
	}
}

func (p *placer) target(into string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if into != "" {
		if !p.made[into] {
			return "", fmt.Errorf("%s is no folder this placer made", into)
		}
		return into, nil
	}
	p.serial++
	folder := filepath.Join(p.root, fmt.Sprintf("p%d", p.serial))
	if err := os.Mkdir(folder, 0o755); err != nil {
		return "", err
	}
	p.made[folder] = true
	return folder, nil
}

func (p *placer) place(in *gob.Decoder, out *gob.Encoder) (string, error) {
	var request placewire.Request
	if err := in.Decode(&request); err != nil {
		return "", err
	}
	if request.Remove != "" {
		return "", p.remove(request.Remove)
	}
	folder, err := p.target(request.Into)
	if err != nil {
		return "", err
	}
	for {
		var entry placewire.Entry
		if err := in.Decode(&entry); err != nil {
			return "", err
		}
		if entry.End {
			return folder, nil
		}
		if entry.Path == "." || !fs.ValidPath(entry.Path) {
			return "", fmt.Errorf("%q is no plain relative path", entry.Path)
		}
		to := filepath.Join(folder, filepath.FromSlash(entry.Path))
		if err := p.checkParent(folder, to); err != nil {
			return "", err
		}
		if entry.Folder {
			if err := os.Mkdir(to, 0o755); err != nil {
				return "", err
			}
			p.mu.Lock()
			p.made[to] = true
			p.placed[to] = true
			p.mu.Unlock()
			continue
		}
		if err := p.file(in, out, entry, to); err != nil {
			return "", err
		}
		p.mu.Lock()
		p.placed[to] = true
		p.mu.Unlock()
	}
}

// remove removes a file or folder this run placed, named by the full path
// the placer stored for it; any other path is refused.
func (p *placer) remove(target string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.placed[target] {
		return fmt.Errorf("%s is nothing this placer placed", target)
	}
	clean := target
	if err := p.checkParent(p.root, clean); err != nil {
		return err
	}
	for sum, held := range p.held {
		if held == clean || strings.HasPrefix(held, clean+string(filepath.Separator)) {
			delete(p.held, sum)
		}
	}
	for made := range p.made {
		if made == clean || strings.HasPrefix(made, clean+string(filepath.Separator)) {
			delete(p.made, made)
		}
	}
	for placed := range p.placed {
		if placed == clean || strings.HasPrefix(placed, clean+string(filepath.Separator)) {
			delete(p.placed, placed)
		}
	}
	return os.RemoveAll(clean)
}

// checkParent refuses a path whose parent folder is a link or no folder.
func (p *placer) checkParent(folder, to string) error {
	parent := filepath.Dir(to)
	for parent != folder {
		info, err := os.Lstat(parent)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is no folder", parent)
		}
		parent = filepath.Dir(parent)
	}
	return nil
}

func (p *placer) file(in *gob.Decoder, out *gob.Encoder, entry placewire.Entry, to string) error {
	mode := os.FileMode(0o644)
	if entry.Exec {
		mode = 0o755
	}
	p.mu.Lock()
	held := p.held[entry.Sum]
	p.mu.Unlock()
	if err := out.Encode(placewire.Want{Send: held == ""}); err != nil {
		return err
	}
	file, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, mode)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	var written int64
	if held != "" {
		source, err := os.Open(held)
		if err != nil {
			return err
		}
		written, err = io.Copy(io.MultiWriter(file, hash), source)
		source.Close()
		if err != nil {
			return err
		}
	} else {
		for written < entry.Size {
			var data placewire.Data
			if err := in.Decode(&data); err != nil {
				return err
			}
			if len(data.Bytes) == 0 || written+int64(len(data.Bytes)) > entry.Size {
				return fmt.Errorf("%s: bytes beyond the announced size", entry.Path)
			}
			if _, err := file.Write(data.Bytes); err != nil {
				return err
			}
			hash.Write(data.Bytes)
			written += int64(len(data.Bytes))
		}
	}
	if written != entry.Size || [sha256.Size]byte(hash.Sum(nil)) != entry.Sum {
		return fmt.Errorf("%s: the bytes differ from the announced digest", entry.Path)
	}
	if err := file.Chmod(mode); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if held == "" {
		p.mu.Lock()
		p.held[entry.Sum] = to
		p.mu.Unlock()
	}
	return nil
}
