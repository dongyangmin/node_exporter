#!/bin/bash

rootfs=$(dirname $(dirname $(readlink -f "${BASH_SOURCE[0]}")))
[ ! -d /var/targets ] && mkdir /var/targets
[ ! -d /run/ugreen ] && mkdir -p /run/ugreen
ln -fsn $rootfs/sbin/node_exporter /var/targets/node_exporter
chmod 0755 $rootfs/sbin/node_exporter
