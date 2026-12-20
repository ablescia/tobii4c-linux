package sessionbus

import (
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"testing"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/ablescia/tobii4c-linux/internal/gaze"
)

// Usa un bus privato e campioni sintetici, senza toccare il tracker reale.
func TestSessionBus(t *testing.T) {
	if os.Getenv("TOBII_TEST_BUS") == "" {
		if _, err := exec.LookPath("dbus-run-session"); err != nil {
			t.Skip(err)
		}
		cmd := exec.Command("dbus-run-session", "--", os.Args[0], "-test.run=^TestSessionBus$", "-test.timeout=15s")
		cmd.Env = append(os.Environ(), "TOBII_TEST_BUS=1", "DISPLAY=:99")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}

	s, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Device(true, []string{"", "IS4", "", "2.27"}, true)

	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client := conn.Object(name, path)

	t.Run("DeviceInfo", func(t *testing.T) {
		var model, firmware string
		if err := client.Call(name+".GetDeviceInfo", 0).Store(&model, &firmware); err != nil {
			t.Fatal(err)
		}
		if model != "IS4" || firmware != "2.27" {
			t.Fatalf("identità inattesa: %q, %q", model, firmware)
		}
		var props map[string]dbus.Variant
		if err := client.Call("org.freedesktop.DBus.Properties.GetAll", 0, name).Store(&props); err != nil {
			t.Fatal(err)
		}
		if props["Connected"].Value() != true || props["Calibrated"].Value() != true || props["FirmwareVersion"].Value() != firmware {
			t.Fatalf("proprietà inattese: %v", props)
		}
	})

	t.Run("ConcurrentStreams", func(t *testing.T) {
		// Invia il campione solo quando tutti gli otto lettori sono pronti.
		for seq := uint64(1); seq <= 20; seq++ {
			calls := make([]*dbus.Call, 8)
			for i := range calls {
				calls[i] = client.Go(name+".OpenStream", 0, nil)
			}
			var readers []int
			for _, call := range calls {
				readers = append(readers, streamFD(t, <-call.Done))
			}
			s.Write(&gaze.Sample{Seq: seq, Presence: 2})
			for _, fd := range readers {
				checkSample(t, fd, seq)
				unix.Close(fd)
			}
		}
	})

	t.Run("StreamLimit", func(t *testing.T) {
		for range 64 {
			fd := streamFD(t, client.Call(name+".OpenStream", 0))
			defer unix.Close(fd)
		}
		checkBusError(t, client.Call(name+".OpenStream", 0).Err, "org.freedesktop.DBus.Error.LimitsExceeded")
	})

	t.Run("SlowReader", func(t *testing.T) {
		slow := streamFD(t, client.Call(name+".OpenStream", 0))
		defer unix.Close(slow)
		a := streamFD(t, client.Call(name+".OpenStream", 0))
		defer unix.Close(a)
		b := streamFD(t, client.Call(name+".OpenStream", 0))
		defer unix.Close(b)
		for seq := uint64(1); seq <= 151; seq++ {
			s.Write(&gaze.Sample{Seq: seq, Presence: 2})
			checkSample(t, a, seq)
			checkSample(t, b, seq)
		}
		checkSample(t, slow, 1)
	})

	// La chiusura dell'ultima copia del descrittore deve provocare EPIPE.
	s.streams.send([]byte{0})
	s.streams.mu.Lock()
	remaining := len(s.streams.clients)
	s.streams.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("socket ancora aperti: %d", remaining)
	}

	t.Run("Calibration", func(t *testing.T) {
		if err := client.Call(name+".StartCalibration", 0).Err; err != nil {
			t.Fatal(err)
		}
		checkBusError(t, client.Call(name+".StartCalibration", 0).Err, name+".Busy")
		select {
		case <-s.Requests:
			s.Finished(true)
		default:
			t.Fatal("richiesta assente")
		}
	})
}

func streamFD(t *testing.T, call *dbus.Call) int {
	t.Helper()
	var received dbus.UnixFD
	if err := call.Store(&received); err != nil {
		t.Fatal(err)
	}
	fd := int(received)
	kind, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE)
	if err != nil || kind != unix.SOCK_SEQPACKET {
		unix.Close(fd)
		t.Fatalf("tipo socket: %d, errore: %v", kind, err)
	}
	return fd
}

func checkSample(t *testing.T, fd int, seq uint64) {
	t.Helper()
	var packet [256]byte
	n, _, err := unix.Recvfrom(fd, packet[:], 0)
	if err != nil {
		t.Fatal(err)
	}
	if n != 192 || string(packet[:5]) != "T4CG\x02" || packet[124] != 2 {
		t.Fatalf("pacchetto non valido: %d byte, intestazione %q, presenza %d", n, packet[:5], packet[124])
	}
	if got := binary.LittleEndian.Uint64(packet[8:]); got != seq {
		t.Fatalf("sequenza: ricevuta %d, attesa %d", got, seq)
	}
}

func checkBusError(t *testing.T, err error, want string) {
	t.Helper()
	var e dbus.Error
	if !errors.As(err, &e) || e.Name != want {
		t.Fatalf("errore D-Bus: ricevuto %v, atteso %s", err, want)
	}
}
