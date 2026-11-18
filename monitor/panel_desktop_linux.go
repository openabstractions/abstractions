package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

func runLinuxDesktopPanel(page string) error {
	setup.RemoveArchiveSpool()
	run, err := newPanelRunForLaunch(page)
	if err != nil {
		return err
	}
	self, err := identity.Self()
	if err != nil || self.Kind != "posix" || self.UID < 0 || self.Container.In() {
		return errors.New("the Linux desktop Panel requires the local account")
	}
	server, listeners, access, err := bindLinuxDesktopPanel(run, self.UID)
	if err != nil {
		return err
	}
	defer server.Close() //unchecked: Serve or launcher already supplies the answer
	for _, listener := range listeners {
		defer listener.Close() //unchecked: also release listeners Serve has not reached
	}
	opener, err := panelOpener(systemPanelOpenerFS())
	if err != nil {
		slog.Warn("{cause}; the sentence for the person: Can't open OpenAbstractions because this PC has no program to open web pages. Install xdg-utils and try again.", "component", "panel", "cause", err)
		return err
	}
	command := exec.Command(opener[0], append(opener[1:], access.openingURL())...)
	if err := command.Start(); err != nil {
		return fmt.Errorf("%s could not start the Linux Panel browser", opener[0])
	}
	opened := make(chan error, 1)
	go func() { opened <- command.Wait() }()
	timer := time.NewTimer(time.Until(access.expires))
	defer timer.Stop()
	expired := timer.C
	served := make(chan error, len(listeners))
	for _, listener := range listeners {
		go func() { served <- server.Serve(listener) }()
	}
	for {
		select {
		case err := <-opened:
			opened = nil
			if err != nil && !access.opened() {
				return fmt.Errorf("%s could not open the Linux Panel browser", opener[0])
			}
		case <-expired:
			expired = nil
			if !access.opened() {
				return errors.New("the Linux Panel link expired before the browser opened it")
			}
		case err := <-served:
			return err
		}
	}
}

// Both exclusive per-account browser listeners hold the same ephemeral port.
// A collision on IPv6 redraws the IPv4 port instead of using only one family.
func desktopPanelListeners() ([]net.Listener, int, error) {
	const anyPortAttempts = 16
	for range anyPortAttempts {
		v4, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return nil, 0, err
		}
		port := v4.Addr().(*net.TCPAddr).Port
		v6, err := net.Listen("tcp6", net.JoinHostPort("::1", strconv.Itoa(port)))
		if err == nil {
			return []net.Listener{v4, v6}, port, nil
		}
		if desktopIPv6Unavailable(err) {
			probe, probeErr := net.Listen("tcp6", "[::1]:0")
			if desktopIPv6Unavailable(probeErr) {
				slog.Warn("Linux Panel serves IPv4 loopback alone because IPv6 loopback is unavailable failed", "component", "Linux Panel serves IPv4 loopback alone because IPv6 loopback is unavailable", "cause", probeErr)
				return []net.Listener{v4}, port, nil
			}
			if probeErr != nil {
				return nil, 0, errors.Join(probeErr, v4.Close())
			}
			probe.Close() //unchecked: the probe never accepts a connection
		}
		v4.Close() //unchecked: release the unused port before returning or redrawing it
		if !errors.Is(err, syscall.EADDRINUSE) {
			return nil, 0, err
		}
	}
	return nil, 0, errors.New("could not hold a Linux Panel port on both loopbacks")
}

func desktopIPv6Unavailable(err error) bool {
	return errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.EPROTONOSUPPORT)
}

func bindLinuxDesktopPanel(run *panelRun, uid int) (*http.Server, []net.Listener, *desktopPanelAccess, error) {
	listeners, port, err := desktopPanelListeners()
	if err != nil {
		return nil, nil, nil, err
	}
	for i, listener := range listeners {
		listeners[i] = desktopPanelListener{listener}
	}
	host := desktopPanelHost(port, len(listeners) == 2)
	access := newDesktopPanelAccess(host, run, uid, desktopPanelRequestPeer)
	server := &http.Server{
		Handler:           access.handler(run.panel.handler(desktopPanelRouteKey)),
		ReadHeaderTimeout: 5 * time.Second,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, desktopPanelPeerKey{}, c)
		},
	}
	return server, listeners, access, nil
}

func desktopPanelHost(port int, dual bool) string {
	host := "127.0.0.1"
	if dual {
		host = "localhost"
	}
	// In the IPv4-only case, the origin must still name a held address if
	// the machine later starts resolving localhost to ::1 again.
	return net.JoinHostPort(host, strconv.Itoa(port))
}

type desktopPanelPeerKey struct{}

func desktopPanelRequestPeer(r *http.Request) (identity.User, error) {
	conn, ok := r.Context().Value(desktopPanelPeerKey{}).(*desktopPanelConn)
	if !ok {
		return identity.User{}, errors.New("Linux Panel connection was not bound")
	}
	conn.mu.Lock()
	defer conn.mu.Unlock()
	if conn.binding == nil {
		return identity.User{}, errors.New("Linux Panel peer was not bound")
	}
	peer, err := conn.binding.Peer()
	if err != nil {
		return identity.User{}, err
	}
	return peer.User.AtLeast(identity.ProofKernel)
}

type desktopPanelListener struct{ net.Listener }

func (l desktopPanelListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &desktopPanelConn{Conn: conn, acceptedAt: time.Now()}, nil
}

// Bind before reading the peer's first HTTP byte. Each connection's reader
// performs its own binding, so the listening loop can accept another peer.
type desktopPanelConn struct {
	net.Conn
	acceptedAt time.Time
	mu         sync.Mutex
	once       sync.Once
	binding    *identity.Binding
	bindErr    error
	closed     bool
}

func (c *desktopPanelConn) bind() {
	binding, err := identity.BindLoopback(c.Conn, &identity.Options{ConnectedAt: c.acceptedAt, SkipCodeSignature: true})
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		c.bindErr = net.ErrClosed
		if binding != nil {
			binding.Close() //unchecked: the connection already closed while the binding finished
		}
		return
	}
	c.binding, c.bindErr = binding, err
}

func (c *desktopPanelConn) Read(buf []byte) (int, error) {
	c.once.Do(c.bind)
	if c.bindErr != nil {
		return 0, fmt.Errorf("Linux Panel connection: %w", c.bindErr)
	}
	return c.Conn.Read(buf)
}

func (c *desktopPanelConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	var release error
	if c.binding != nil {
		release = c.binding.Close()
		c.binding = nil
	}
	return errors.Join(release, c.Conn.Close())
}

// systemPanelOpenerFS reads the real file system.
func systemPanelOpenerFS() panelOpenerFS {
	return panelOpenerFS{resolve: filepath.EvalSymlinks, lstat: func(path string) (fs.FileMode, uint32, error) {
		info, err := os.Lstat(path)
		if err != nil {
			return 0, 0, err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return 0, 0, errors.New("no owner for " + path)
		}
		return info.Mode(), st.Uid, nil
	}}
}
