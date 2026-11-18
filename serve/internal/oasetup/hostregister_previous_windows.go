package oasetup

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

const HostPreviousFile = "host-previous.json"

// hostPreviousLimit bounds the kept host commands record.
const hostPreviousLimit = 1 << 20

type previousHostCommands struct {
	Incoming  string            `json:"incoming"`
	Template  string            `json:"template"`
	Instances map[string]string `json:"instances"`
}

// HostCommandsAccess reads and changes the service commands of the template
// and its instances.
type HostCommandsAccess struct {
	List    func() ([]string, error)
	Current func(name string) (string, error)
	Change  func(name, command string) error
}

// secureHostPreviousDirectory and requireHostPreviousOwner hold the record to
// the administrator-owned upgrade directory. Tests replace them.
var (
	SecureHostPreviousDirectory = secureMachineDirectories
	RequireHostPreviousOwner    = requireAdministrativeOwner
)

var PreviousHostPath = func() (string, error) {
	dir, err := upgradeDirectory("machine")
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, HostPreviousFile), nil
}

// KeepPreviousHostCommands records the current commands for incoming. A
// template that is not registered records an empty command.
func KeepPreviousHostCommands(incoming, template string, access HostCommandsAccess) error {
	if incoming == "" {
		return errors.New("the incoming product code is empty")
	}
	record := previousHostCommands{Incoming: incoming, Instances: map[string]string{}}
	command, err := access.Current(template)
	switch {
	case errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST):
	case err != nil:
		return fmt.Errorf("reading the registered host command: %w", err)
	default:
		record.Template = command
	}
	names, err := access.List()
	if err != nil {
		return fmt.Errorf("cannot enumerate host service instances: %w", err)
	}
	for _, name := range names {
		command, err := access.Current(name)
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			continue
		}
		if err != nil {
			return fmt.Errorf("reading the command of %s: %w", name, err)
		}
		record.Instances[name] = command
	}
	path, err := PreviousHostPath()
	if err != nil {
		return err
	}
	if err := SecureHostPreviousDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	body, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return cas.ReplaceLimit(path, hostPreviousLimit, body)
}

// RestorePreviousHostCommands writes back the commands kept for incoming and
// removes the record. It tries every service and reports each failure; an
// instance that is gone stays gone, and a template that was not registered
// before keeps the new command, which the restored files run.
func RestorePreviousHostCommands(incoming, template string, folders []string, access HostCommandsAccess, output io.Writer) error {
	path, err := PreviousHostPath()
	if err != nil {
		return err
	}
	if err := RequireHostPreviousOwner(filepath.Dir(path)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return printLine(output, "no host command was kept")
		}
		return err
	}
	body, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return printLine(output, "no host command was kept")
	}
	if err != nil {
		return err
	}
	if err := RequireHostPreviousOwner(path); err != nil {
		return err
	}
	var record previousHostCommands
	if err := json.Unmarshal(body, &record); err != nil {
		return fmt.Errorf("the kept host commands are unreadable: %w", err)
	}
	if incoming == "" || record.Incoming != incoming {
		return printLine(output, "the kept host commands belong to another installation; nothing changed")
	}
	var failed []error
	restore := func(name, command string) {
		if !SupervisorHostCommand(command, folders) {
			failed = append(failed, fmt.Errorf("%s: the kept command names no supervisor image of a recorded upgrade folder", name))
			return
		}
		now, err := access.Current(name)
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) || err == nil && now == command {
			return
		}
		if err := access.Change(name, command); err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", name, err))
		}
	}
	if record.Template != "" {
		restore(template, record.Template)
	}
	for name, command := range record.Instances {
		restore(name, command)
	}
	if err := errors.Join(failed...); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return printLine(output, "restored the previous host commands")
}

// commandsAccess opens the service manager for reading and changing service
// commands.
func (r hostRegistrar) commandsAccess() (HostCommandsAccess, func(), error) {
	m, err := r.Manager(windows.SC_MANAGER_CONNECT | windows.SC_MANAGER_ENUMERATE_SERVICE)
	if err != nil {
		return HostCommandsAccess{}, nil, fmt.Errorf("reading the host registration needs an administrator token: %w", err)
	}
	access := HostCommandsAccess{
		List: func() ([]string, error) { return instances(m, r.Name) },
		Current: func(name string) (string, error) {
			s, err := openService(m, name, windows.SERVICE_QUERY_CONFIG)
			if err != nil {
				return "", err
			}
			defer s.Close()
			config, err := s.Config()
			return config.BinaryPathName, err
		},
		Change: func(name, command string) error {
			s, err := openService(m, name, windows.SERVICE_CHANGE_CONFIG)
			if err != nil {
				return err
			}
			defer s.Close()
			binary, err := windows.UTF16PtrFromString(command)
			if err != nil {
				return err
			}
			return windows.ChangeServiceConfig(s.Handle, windows.SERVICE_NO_CHANGE, windows.SERVICE_NO_CHANGE,
				windows.SERVICE_NO_CHANGE, binary, nil, nil, nil, nil, nil, nil)
		},
	}
	return access, func() { windows.CloseServiceHandle(m) }, nil
}

// SupervisorHostCommand reports a service command that starts a supervisor
// image (RegisteredSupervisorImage) in the tools folder of one of folders,
// the upgrade's recorded install folders, with the image path quoted as
// Windows escapes it or always quoted.
func SupervisorHostCommand(command string, folders []string) bool {
	image, ok := strings.CutSuffix(command, " serve supervisor --service")
	if !ok {
		return false
	}
	if len(image) >= 2 && image[0] == '"' && image[len(image)-1] == '"' {
		image = image[1 : len(image)-1]
	}
	tools := filepath.Dir(image)
	if !filepath.IsAbs(image) || !fileid.SamePathName(filepath.Base(tools), "tools") ||
		!containsFolder(folders, filepath.Dir(tools)) || RegisteredSupervisorImage(tools, HostServiceCommand(image)) == "" {
		return false
	}
	return command == HostServiceCommand(image) || command == `"`+image+`" serve supervisor --service`
}

// RemovePreviousHostCommands deletes the kept host commands once an upgrade
// has committed.
func RemovePreviousHostCommands() error {
	path, err := PreviousHostPath()
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
