// host-run runs a zfsutils command in the host's mount namespace.
//
// A strictly confined snap runs in its own mount namespace, so mounts made by
// `zfs mount` from inside the snap are not visible to the rest of the system.
// host-run asks systemd (which runs unconfined, in the host namespace) to
// start a transient oneshot service that runs the command, waits for it to
// finish, and exits with the command's exit status. The snap's zfs, zpool,
// mount.zfs and fsck.zfs apps all go through it, so they behave as if run on the host.
//
// It only uses the D-Bus calls the checkbox-support interface allows:
// StartTransientUnit and KillUnit on org.freedesktop.systemd1.Manager, plus
// the JobRemoved signal. It does not call Subscribe or read unit properties,
// which is why it does not use systemd-run. The exit status is passed back
// through a file in /run/snap.<snap>/, which is the same directory inside the
// snap and on the host.
//
// systemd only lets root start units, so for other users (and when
// ZFSUTILS_IN_SNAP=1 is set) the command runs directly inside the snap.
// Read-only commands such as `zfs list` work fine that way.
package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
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
// relative to $SNAP. zfs, zpool, mount.zfs and fsck.zfs are the wrapper
// scripts at the root of the snap; the zfs-* commands are the OpenZFS init scripts from the
// zfsutils-linux package, patched at build time to find zfs-functions and the
// tools under $SNAP (see snap/local/patch-init-scripts).
var allowedCommands = map[string]string{
	"zfs":          "zfs",
	"zpool":        "zpool",
	"mount.zfs":    "mount.zfs",
	"fsck.zfs":     "fsck.zfs",
	"zfs-import":   "etc/init.d/zfs-import",
	"zfs-load-key": "etc/init.d/zfs-load-key",
	"zfs-mount":    "etc/init.d/zfs-mount",
	"zfs-share":    "etc/init.d/zfs-share",
}

// Environment variables passed through from the caller to the command.
var passEnvPrefixes = []string{"TERM=", "LANG=", "LC_", "TZ=", "COLUMNS=", "ZFS_", "ZPOOL_", "ZDB_"}

func usage() {
	fmt.Fprintf(os.Stderr, `usage: host-run [--fallback] [--boot] <command> [args...]

Runs the command in the host mount namespace via a transient systemd unit.

Commands:
  zfs, zpool, mount.zfs, fsck.zfs
  zfs-import, zfs-load-key, zfs-mount, zfs-share   (init scripts: start|stop)

Options:
  --fallback  if systemd can't be reached (e.g. checkbox-support is not
              connected), warn and run the command inside the snap instead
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

// errNoHost means systemd could not be asked to run the command, as opposed
// to the command itself failing.
type errNoHost struct{ err error }

func (e errNoHost) Error() string { return e.err.Error() }
func (e errNoHost) Unwrap() error { return e.err }

func main() {
	args := os.Args[1:]
	fallback, boot := false, false
	for len(args) > 0 && strings.HasPrefix(args[0], "--") {
		switch args[0] {
		case "--fallback":
			fallback = true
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

	snapDir := os.Getenv("SNAP")
	if snapDir == "" {
		fmt.Fprintln(os.Stderr, "host-run: SNAP is not set; host-run must run inside the zfsutils snap")
		os.Exit(1)
	}
	// $SNAP is /snap/<name>/<revision>, which is the same path on the host,
	// so the host can execute the snap's scripts directly.
	command := filepath.Join(snapDir, allowedCommands[args[0]])

	if os.Geteuid() != 0 || os.Getenv("ZFSUTILS_IN_SNAP") == "1" {
		runInSnap(command, args[1:])
	}

	code, err := runOnHost(command, args[1:], boot)
	if err != nil {
		var noHost errNoHost
		if fallback && errors.As(err, &noHost) {
			fmt.Fprintf(os.Stderr, "host-run: warning: %v\n"+
				"host-run: running inside the snap instead; mounts will not be visible to the rest of the system.\n"+
				"host-run: to fix this run: snap connect %s:checkbox-support\n",
				err, os.Getenv("SNAP_INSTANCE_NAME"))
			runInSnap(command, args[1:])
		}
		fmt.Fprintf(os.Stderr, "host-run: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

// runInSnap replaces this process with the command, inside the snap.
func runInSnap(command string, args []string) {
	err := syscall.Exec(command, append([]string{command}, args...), os.Environ())
	fmt.Fprintf(os.Stderr, "host-run: running %s: %v\n", command, err)
	os.Exit(1)
}

func runOnHost(command string, args []string, boot bool) (int, error) {
	unitName, err := newUnitName()
	if err != nil {
		return 1, err
	}

	// The command's exit status is written here by the unit. /run/snap.<snap>
	// is writable from the snap by default and is the same path on the host.
	statusDir := filepath.Join("/run", "snap."+os.Getenv("SNAP_INSTANCE_NAME"), "host-run")
	if err := os.MkdirAll(statusDir, 0o700); err != nil {
		return 1, err
	}
	statusFile := filepath.Join(statusDir, strings.TrimSuffix(unitName, ".service")+".status")
	defer os.Remove(statusFile)

	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return 1, errNoHost{fmt.Errorf("connecting to the system bus: %w", err)}
	}
	defer conn.Close()

	// Listen for JobRemoved before starting the job so we cannot miss it.
	if err := conn.AddMatchSignal(
		dbus.WithMatchObjectPath(systemdPath),
		dbus.WithMatchInterface(managerIface),
		dbus.WithMatchMember("JobRemoved"),
	); err != nil {
		return 1, errNoHost{fmt.Errorf("adding JobRemoved match: %w", err)}
	}
	signals := make(chan *dbus.Signal, 16)
	conn.Signal(signals)

	env := []string{
		"SNAP=" + os.Getenv("SNAP"),
		"SNAP_ARCH=" + os.Getenv("SNAP_ARCH"),
		"SNAP_NAME=" + os.Getenv("SNAP_NAME"),
		"SNAP_INSTANCE_NAME=" + os.Getenv("SNAP_INSTANCE_NAME"),
		"SNAP_REVISION=" + os.Getenv("SNAP_REVISION"),
		"HOST_RUN_STATUS=" + statusFile,
	}
	for _, kv := range os.Environ() {
		for _, prefix := range passEnvPrefixes {
			if strings.HasPrefix(kv, prefix) {
				env = append(env, kv)
				break
			}
		}
	}
	if boot {
		env = append(env, "init=/sbin/init")
	}

	// Run the command through sh so its exit status can be recorded; the
	// unit still fails if the command does, so it shows up in the journal.
	const shim = `"$@"; rc=$?; echo "$rc" > "$HOST_RUN_STATUS"; exit "$rc"`
	argv := append([]string{"/bin/sh", "-c", shim, "sh", command}, args...)

	props := []unitProperty{
		prop("Description", "zfsutils on host: "+strings.Join(append([]string{filepath.Base(command)}, args...), " ")),
		prop("Type", "oneshot"),
		prop("Environment", env),
		prop("ExecStart", []execCommand{{Path: "/bin/sh", Argv: argv}}),
		// Clean up the unit afterwards even if it failed.
		prop("CollectMode", "inactive-or-failed"),
		// Hand our stdio to the unit so output, prompts (e.g. zfs load-key)
		// and pipes work as if the command ran here.
		prop("StandardInputFileDescriptor", dbus.UnixFD(0)),
		prop("StandardOutputFileDescriptor", dbus.UnixFD(1)),
		prop("StandardErrorFileDescriptor", dbus.UnixFD(2)),
	}
	if cwd, err := os.Getwd(); err == nil {
		// "-": don't fail if the directory doesn't exist on the host.
		props = append(props, prop("WorkingDirectory", "-"+cwd))
	}

	manager := conn.Object(systemdDest, systemdPath)
	var jobPath dbus.ObjectPath
	call := manager.Call(managerIface+".StartTransientUnit", 0,
		unitName, "fail", props, []struct {
			Name  string
			Props []unitProperty
		}{})
	if call.Err != nil {
		return 1, errNoHost{fmt.Errorf("asking systemd to start %s: %w", unitName, call.Err)}
	}
	if err := call.Store(&jobPath); err != nil {
		return 1, fmt.Errorf("reading job path: %w", err)
	}

	// Pass Ctrl-C / stop on to the unit.
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	var lastSignal syscall.Signal

	for {
		select {
		case sig := <-interrupts:
			lastSignal = sig.(syscall.Signal)
			manager.Call(managerIface+".KillUnit", 0, unitName, "all", int32(lastSignal))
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
			return exitStatus(statusFile, result, lastSignal, unitName)
		}
	}
}

// exitStatus works out the exit code once the unit's start job has finished.
// For a oneshot service that is when the command has exited.
func exitStatus(statusFile, result string, lastSignal syscall.Signal, unitName string) (int, error) {
	if data, err := os.ReadFile(statusFile); err == nil {
		if code, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
			return code, nil
		}
	}
	// No status recorded: the command was killed, or never started.
	if lastSignal != 0 {
		return 128 + int(lastSignal), nil
	}
	if result == "done" {
		return 0, nil
	}
	return 1, fmt.Errorf("%s %s (see: journalctl -u %s)", unitName, result, unitName)
}

func newUnitName() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "zfsutils-host-run-" + hex.EncodeToString(b) + ".service", nil
}
