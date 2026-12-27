package service

import (
	"bytes"
	"context"
	"errors"
	"golang.org/x/sys/unix"
)

// No outbound connections. The only writer of the reply is the host adapter.
// A nonce guards against an old response after cancellation or restart.
func sourcePipe(ctx context.Context, dir, request string) ([]byte, error) {
	open := func(which string, mode int) (int, error) {
		fd, err := unix.Open(dir+"/"+which, mode|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return -1, err
		}
		var m unix.Stat_t
		if unix.Fstat(fd, &m) != nil || m.Mode&unix.S_IFMT != unix.S_IFIFO || m.Uid != 0 || m.Mode&0007 != 0 || which == "reply" && m.Mode&0020 != 0 {
			unix.Close(fd)
			return -1, errors.New("unsafe_pipe")
		}
		return fd, nil
	}
	reply, err := open("reply", unix.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer unix.Close(reply)
	req, err := open("request", unix.O_WRONLY)
	if err != nil {
		return nil, err
	}
	n, err := unix.Write(req, []byte(request))
	unix.Close(req)
	if err != nil || n != len(request) {
		return nil, errors.New("pipe_write")
	}
	fds := []unix.PollFd{{Fd: int32(reply), Events: unix.POLLIN}}
	data := make([]byte, 0, 32768)
	buf := make([]byte, 32768)
	for len(data) <= 2000100 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, err := unix.Poll(fds, 120)
		if err == unix.EINTR || n == 0 && err == nil {
			continue
		}
		if err != nil || fds[0].Revents&unix.POLLIN == 0 {
			break
		}
		got, err := unix.Read(reply, buf)
		if err == unix.EAGAIN || err == unix.EINTR {
			continue
		}
		if err != nil || got == 0 {
			break
		}
		data = append(data, buf[:got]...)
		if bytes.HasSuffix(data, []byte("\n")) {
			return data[:len(data)-1], nil
		}
	}
	return nil, errors.New("incomplete_pipe")
}
