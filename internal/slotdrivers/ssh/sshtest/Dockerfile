# A machine reached over SSH, for the tests of the ssh slot driver. Its host
# key is made when it starts, and its only user is given one key.
FROM alpine:3
RUN apk add --no-cache openssh-server git tmux \
 && adduser -D -s /bin/sh box \
 && passwd -u box \
 && mkdir -p /home/box/.ssh \
 && chown box:box /home/box/.ssh \
 && chmod 700 /home/box/.ssh
COPY start.sh /start.sh
EXPOSE 22
ENTRYPOINT ["/bin/sh", "/start.sh"]
