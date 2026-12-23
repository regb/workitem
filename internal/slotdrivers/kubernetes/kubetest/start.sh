# A cluster of one node, as this container's first process: k3s stops with
# it. The cluster stops by itself after LIFETIME seconds, an hour unless
# set, should its test be killed before removing it.
#
# cgroup v2: a group whose children have controllers holds no processes.
if [ -f /sys/fs/cgroup/cgroup.controllers ]; then
  mkdir -p /sys/fs/cgroup/init
  for p in $(cat /sys/fs/cgroup/cgroup.procs); do
    echo "$p" > /sys/fs/cgroup/init/cgroup.procs 2>/dev/null
  done
  sed -e 's/ / +/g' -e 's/^/+/' < /sys/fs/cgroup/cgroup.controllers > /sys/fs/cgroup/cgroup.subtree_control
fi
(sleep "${LIFETIME:-3600}"; kill -TERM 1) &
exec k3s server --disable traefik,metrics-server,servicelb,coredns,local-storage --disable-helm-controller --disable-network-policy --disable-cloud-controller
