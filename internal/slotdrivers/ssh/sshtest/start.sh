# AUTHORIZED_KEY is the user's key. The machine stops by itself after
# LIFETIME seconds, an hour unless set, should its test be killed before
# removing it; 0 is for ever.
set -e
ssh-keygen -A >/dev/null
printf '%s\n' "$AUTHORIZED_KEY" > /home/box/.ssh/authorized_keys
chown box:box /home/box/.ssh/authorized_keys
chmod 600 /home/box/.ssh/authorized_keys
unset AUTHORIZED_KEY
mkdir -p /run/sshd
[ "${LIFETIME:-3600}" = 0 ] || (sleep "${LIFETIME:-3600}"; kill -TERM 1) &
exec /usr/sbin/sshd -D -e
