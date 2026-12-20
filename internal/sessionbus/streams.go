package sessionbus

import (
	"sync"
	"sync/atomic"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// godbus invia la risposta dopo il ritorno di OpenStream. Il descrittore
// locale resta valido fino a RetireSerial, anche in caso di errore di invio.
type replies struct {
	next atomic.Uint32
	fds  sync.Map // numero di serie della risposta → descrittore da chiudere
}

func (r *replies) GetSerial() uint32 {
	for {
		if n := r.next.Add(1); n != 0 {
			return n
		}
	}
}

func (r *replies) outgoing(m *dbus.Message) {
	if m.Type == dbus.TypeMethodReply && len(m.Body) == 1 {
		if fd, ok := m.Body[0].(dbus.UnixFD); ok {
			r.fds.Store(m.Serial(), fd)
		}
	}
}

func (r *replies) RetireSerial(n uint32) {
	if fd, ok := r.fds.LoadAndDelete(n); ok {
		unix.Close(int(fd.(dbus.UnixFD)))
	}
}

const maxStreams = 64

// Solo il lato di scrittura resta al servizio. Il mutex protegge anche
// dalla chiusura e dal riuso del numero di descrittore durante send.
type streams struct {
	mu      sync.Mutex
	clients []unix.PollFd
	closed  bool
}

func (s *streams) remove(i int) {
	unix.Close(int(s.clients[i].Fd))
	last := len(s.clients) - 1
	s.clients[i] = s.clients[last]
	s.clients = s.clients[:last]
}

func (s *streams) open() (dbus.UnixFD, *dbus.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return -1, dbus.MakeFailedError(dbus.ErrClosed)
	}
	// Durante una pausa USB non ci sono invii che rilevino le chiusure.
	// Recupera gli slot al prossimo abbonamento senza un timer periodico.
	if len(s.clients) > 0 {
		if n, _ := unix.Poll(s.clients, 0); n > 0 {
			for i := len(s.clients) - 1; i >= 0; i-- {
				if s.clients[i].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 {
					s.remove(i)
				}
			}
		}
	}
	if len(s.clients) >= maxStreams {
		return -1, dbus.NewError("org.freedesktop.DBus.Error.LimitsExceeded", []any{"Stream limit reached"})
	}
	fd, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return -1, dbus.MakeFailedError(err)
	}
	if err = unix.SetsockoptInt(fd[0], unix.SOL_SOCKET, unix.SO_SNDBUF, 16384); err == nil {
		err = unix.Shutdown(fd[1], unix.SHUT_WR)
	}
	if err != nil {
		unix.Close(fd[0])
		unix.Close(fd[1])
		return -1, dbus.MakeFailedError(err)
	}
	s.clients = append(s.clients, unix.PollFd{Fd: int32(fd[0])})
	return dbus.UnixFD(fd[1]), nil
}

func (s *streams) send(packet []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.clients) - 1; i >= 0; i-- {
		err := unix.Send(int(s.clients[i].Fd), packet, unix.MSG_DONTWAIT|unix.MSG_NOSIGNAL)
		if err != nil && err != unix.EAGAIN && err != unix.EINTR {
			s.remove(i)
		}
	}
}

func (s *streams) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for len(s.clients) > 0 {
		s.remove(0)
	}
}
