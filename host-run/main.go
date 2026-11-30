// host-run runs a zfsutils command in the host's mount namespace.
//
// A strictly confined snap runs in its own mount namespace, so mounts made by
// `zfs mount` from inside the snap are not visible to the rest of the system.
// host-run asks systemd (which runs unconfined, in the host namespace) to
// start a transient oneshot service that runs the command, then waits for it
// to finish.
//
// It only uses the D-Bus calls the checkbox-support interface allows:
// StartTransientUnit and KillUnit on org.freedesktop.systemd1.Manager, plus
// the JobRemoved signal. It does not call Subscribe or read unit properties,
// which is why it does not use systemd-run.
package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/godbus/dbus/v5"
)

const (
	systemdDest   = "org.freedesktop.systemd1"
	systemdPath   = dbus.ObjectPath("/org/freedesktop/systemd1")
	managerIface  = "org.freedesktop.systemd1.Manager"
	jobRemovedSig = managerIface + ".JobRemoved"
)

// Only these snap commands may be run on the host, mapped to their path
// relative to $SNAP. zfs, zpool and mount.zfs are the wrapper scripts at the
// root of the snap; the zfs-* commands are the OpenZFS init scripts from the
// zfsutils-linux package, patched at build time to find zfs-functions and the
// tools under $SNAP (see snap/local/patch-init-scripts).
var allowedCommands = map[string]string{
	"zfs":          "zfs",
	"zpool":        "zpool",
	"mount.zfs":    "mount.zfs",
	"zfs-import":   "etc/init.d/zfs-import",
	"zfs-load-key": "etc/init.d/zfs-load-key",
	"zfs-mount":    "etc/init.d/zfs-mount",
	"zfs-share":    "etc/init.d/zfs-share",
}

func usage() {
	fmt.Fprintf(os.Stderr, `usage: host-run [--no-pipe] [--boot] <command> [args...]

Runs the command in the host mount namespace via a transient systemd unit.

Commands:
  zfs, zpool, mount.zfs
  zfs-import, zfs-load-key, zfs-mount, zfs-share   (init scripts: start|stop)

Options:
  --no-pipe   send the command's output to the journal instead of to this
              process's stdout/stderr
  --boot      tell the init scripts they are running from init at boot, as
              sysvinit would (sets init=/sbin/init), so they honour zfs=off
              on the kernel command line
`)
	os.Exit(2)
}

// execCommand is the D-Bus a(sasb) structure systemd accepts for ExecStart
// in transient units: path, argv, ignore-failure.
type execCommand struct {
	Path          string
	Argv          []string
	IgnoreFailure bool
}

// unitProperty is the D-Bus (sv) structure for unit properties.
type unitProperty struct {
	Name  string
	Value dbus.Variant
}

func prop(name string, value interface{}) unitProperty {
	return unitProperty{Name: name, Value: dbus.MakeVariant(value)}
}

func main() {
	args := os.Args[1:]
	pipe, boot := true, false
	for len(args) > 0 && strings.HasPrefix(args[0], "--") {
		switch args[0] {
		case "--no-pipe":
			pipe = false
		case "--boot":
			boot = true
		default:
			usage()
		}
		args = args[1:]
	}
	if len(args) == 0 || allowedCommands[args[0]] == "" {
		usage()
	}

	code, err := run(args, pipe, boot)
	if err != nil {
		fmt.Fprintf(os.Stderr, "host-run: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func run(args []string, pipe, boot bool) (int, error) {
	snapDir := os.Getenv("SNAP")
	if snapDir == "" {
		return 1, errors.New("SNAP is not set; host-run must run inside the zfsutils snap")
	}
	// $SNAP is /snap/<name>/<revision>, which is the same path on the host,
	// so the host can execute the snap's scripts directly.
	wrapper := filepath.Join(snapDir, allowedCommands[args[0]])

	unitName, err := newUnitName()
	if err != nil {
		return 1, err
	}

	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return 1, fmt.Errorf("connecting to the system bus: %w", err)
	}
	defer conn.Close()

	// Listen for JobRemoved before starting the job so we cannot miss it.
	if err := conn.AddMatchSignal(
		dbus.WithMatchObjectPath(systemdPath),
		dbus.WithMatchInterface(managerIface),
		dbus.WithMatchMember("JobRemoved"),
	); err != nil {
		return 1, fmt.Errorf("adding JobRemoved match: %w", err)
	}
	signals := make(chan *dbus.Signal, 16)
	conn.Signal(signals)

	env := []string{
		"SNAP=" + snapDir,
		"SNAP_ARCH=" + os.Getenv("SNAP_ARCH"),
		"SNAP_NAME=" + os.Getenv("SNAP_NAME"),
		"SNAP_REVISION=" + os.Getenv("SNAP_REVISION"),
	}
	if boot {
		env = append(env, "init=/sbin/init")
	}

	props := []unitProperty{
		prop("Description", "zfsutils host command: "+strings.Join(args, " ")),
		prop("Type", "oneshot"),
		prop("Environment", env),
		prop("ExecStart", []execCommand{{
			Path: wrapper,
			Argv: append([]string{wrapper}, args[1:]...),
		}}),
		// Clean up the unit afterwards even if it failed.
		prop("CollectMode", "inactive-or-failed"),
	}
	if pipe {
		// Hand our stdio to the unit so output shows up here, like
		// `systemd-run --pipe`.
		props = append(props,
			prop("StandardInputFileDescriptor", dbus.UnixFD(0)),
			prop("StandardOutputFileDescriptor", dbus.UnixFD(1)),
			prop("StandardErrorFileDescriptor", dbus.UnixFD(2)),
		)
	}

	manager := conn.Object(systemdDest, systemdPath)
	var jobPath dbus.ObjectPath
	call := manager.Call(managerIface+".StartTransientUnit", 0,
		unitName, "fail", props, []struct {
			Name  string
			Props []unitProperty
		}{})
	if call.Err != nil {
		return 1, fmt.Errorf("StartTransientUnit %s: %w", unitName, call.Err)
	}
	if err := call.Store(&jobPath); err != nil {
		return 1, fmt.Errorf("reading job path: %w", err)
	}

	// Pass Ctrl-C / stop on to the unit.
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt, syscall.SIGTERM)

	for {
		select {
		case sig := <-interrupts:
			manager.Call(managerIface+".KillUnit", 0, unitName, "all", int32(sig.(syscall.Signal)))
		case s, ok := <-signals:
			if !ok {
				return 1, errors.New("lost connection to the system bus")
			}
			if s.Name != jobRemovedSig || len(s.Body) < 4 {
				continue
			}
			// JobRemoved(u id, o job, s unit, s result)
			if path, _ := s.Body[1].(dbus.ObjectPath); path != jobPath {
				continue
			}
			result, _ := s.Body[3].(string)
			// For a oneshot service the start job finishes when the command
			// exits, and is "done" only if it exited successfully.
			if result == "done" {
				return 0, nil
			}
			return 1, fmt.Errorf("%s %s (see: journalctl -u %s)", unitName, result, unitName)
		}
	}
}

func newUnitName() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "zfsutils-host-run-" + hex.EncodeToString(b) + ".service", nil
}
