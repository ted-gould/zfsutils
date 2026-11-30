A Snap of the Ubuntu 26.04 zfsutils package for Ubuntu Core 26

## Mounting on the host (prototype)

Commands run from a strictly confined snap mount filesystems in the snap's own
mount namespace, so the rest of the system doesn't see them. To avoid this,
`zfs`, `zpool`, `mount.zfs` and `fsck.zfs` ask systemd to run the real command in a
transient unit, which runs in the host namespace. Output, prompts, pipes and
exit codes work as normal:

```
sudo zfs mount -a
```

This uses the `checkbox-support` interface. That interface is
super-privileged and is never connected automatically, so connect it by hand:

```
sudo snap connect zfsutils:checkbox-support
```

Until it's connected, the commands print a warning and run inside the snap,
where mounts aren't visible to the rest of the system. Commands run as a
non-root user always run inside the snap (systemd only lets root start
units), which is fine for read-only commands such as `zfs list`. Set
`ZFSUTILS_IN_SNAP=1` to run inside the snap as root too.

At boot, the `host-mount` service imports the pools and mounts the datasets.
Until `checkbox-support` is connected it just logs that it can't
(`snap logs zfsutils.host-mount`). Connecting the interface starts it
straight away.

It runs the init scripts that ship in the `zfsutils-linux` package
(`zfs-import`, `zfs-load-key`, `zfs-mount` and `zfs-share`) on the host, so
the OpenZFS maintainers' logic and the settings in `/etc/default/zfs` apply.
The only change made to them at build time is pointing their hardcoded paths
to `zfs-functions` and the `zfs`/`zpool` binaries at the snap
(`snap/local/patch-init-scripts`). The package's `fsck.zfs`, which reports
pool health in fsck's exit codes, gets the same change for its `zpool` path.

Each command runs in a unit named `zfsutils-host-run-*.service`, so its
output is also in the journal (`journalctl -u 'zfsutils-host-run-*'`).
