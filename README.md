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

To import pools from `/etc/zfs/zpool.cache` and mount all datasets at boot
(what `zfs-import-cache.service` and `zfs-mount.service` do on classic
Ubuntu), enable the `host-mount` service:

```
sudo snap start --enable zfsutils.host-mount
```

If a command fails, its output is in the journal under the unit name printed
in the error (`journalctl -u zfsutils-host-run-*.service`).
