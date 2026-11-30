A Snap of the Ubuntu 26.04 zfsutils package for Ubuntu Core 26

## Mounting on the host (prototype)

Commands run from a strictly confined snap mount filesystems in the snap's own
mount namespace, so the rest of the system doesn't see them. To work around
this, `zfsutils.host-run` asks systemd to run the command in a transient unit,
which runs in the host namespace:

```
sudo zfsutils.host-run zfs mount -a
```

It uses the `checkbox-support` interface. That interface is super-privileged
and is never connected automatically, so connect it by hand:

```
sudo snap connect zfsutils:checkbox-support
```

To have the pools imported and datasets mounted at boot, enable the
`host-mount` service:

```
sudo snap start --enable zfsutils.host-mount
```

It runs the init scripts that ship in the `zfsutils-linux` package
(`zfs-import`, `zfs-load-key`, `zfs-mount` and `zfs-share`) on the host, so
the OpenZFS maintainers' logic and the settings in `/etc/default/zfs` apply.
The only change made to them at build time is pointing their hardcoded paths
to `zfs-functions` and the `zfs`/`zpool` binaries at the snap
(`snap/local/patch-init-scripts`). You can also run them by hand:

```
sudo zfsutils.host-run zfs-mount start
```

If a command fails, its output is in the journal under the unit name printed
in the error (`journalctl -u zfsutils-host-run-*.service`).
