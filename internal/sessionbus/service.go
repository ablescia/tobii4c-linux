// Package sessionbus pubblica lo stato del tracker e uno stream privato per lettore.
package sessionbus

import (
	"fmt"
	"os"
	"sync"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"

	"github.com/ablescia/tobii4c-linux/internal/gaze"
	"github.com/ablescia/tobii4c-linux/internal/sink"
)

const (
	name                 = "org.tobii4c.Tracker"
	path dbus.ObjectPath = "/org/tobii4c/Tracker"
)

type Service struct {
	Requests               chan struct{}
	Errors                 chan error
	conn                   *dbus.Conn
	props                  *prop.Properties
	streams                streams
	samples                chan [sink.PacketSize]byte
	done                   chan struct{}
	mu                     sync.Mutex
	connected, calibrating bool
	presence               byte
}

func New() (*Service, error) {
	r := new(replies)
	conn, err := dbus.ConnectSessionBus(dbus.WithSerialGenerator(r), dbus.WithOutgoingInterceptor(r.outgoing))
	if err != nil {
		return nil, fmt.Errorf("session bus: %w", err)
	}
	s := &Service{
		conn: conn, Requests: make(chan struct{}, 1), Errors: make(chan error, 1),
		samples: make(chan [sink.PacketSize]byte, 8), done: make(chan struct{}),
	}
	if err := s.export(); err != nil {
		conn.Close()
		s.streams.close()
		return nil, err
	}
	go s.loop()
	return s, nil
}

func (s *Service) export() error {
	if !s.conn.SupportsUnixFDs() {
		return fmt.Errorf("session bus: Unix FD passing unavailable")
	}
	// Una sola notifica per transizione, anche quando cambiano più proprietà.
	values := prop.Map{name: {
		"Connected": {Value: false}, "Calibrating": {Value: false}, "Calibrated": {Value: false},
		"Model": {Value: ""}, "FirmwareVersion": {Value: ""}, "Presence": {Value: byte(0)},
	}}
	props, err := prop.Export(s.conn, path, values)
	if err != nil {
		return err
	}
	s.props = props
	if err := s.conn.Export(s, path, name); err != nil {
		return err
	}
	api := introspect.Interface{
		Name: name, Methods: introspect.Methods(s),
		Signals: []introspect.Signal{
			{Name: "DeviceConnected"}, {Name: "DeviceDisconnected"},
			{Name: "PresenceChanged", Args: []introspect.Arg{{Type: "y"}}},
			{Name: "CalibrationFinished", Args: []introspect.Arg{{Type: "b"}}},
		},
	}
	for key, p := range values[name] {
		p.Emit = prop.EmitTrue
		api.Properties = append(api.Properties, p.Introspection(key))
	}
	node := &introspect.Node{Name: string(path), Interfaces: []introspect.Interface{api, prop.IntrospectData}}
	if err := s.conn.Export(introspect.NewIntrospectable(node), path, "org.freedesktop.DBus.Introspectable"); err != nil {
		return err
	}
	result, err := s.conn.RequestName(name, dbus.NameFlagDoNotQueue)
	if err != nil {
		return err
	}
	if result != dbus.RequestNameReplyPrimaryOwner {
		return fmt.Errorf("session bus: %s already owned", name)
	}
	return nil
}

func (s *Service) OpenStream(msg dbus.Message) (dbus.UnixFD, *dbus.Error) {
	if msg.Flags&dbus.FlagNoReplyExpected != 0 {
		return -1, nil
	}
	return s.streams.open()
}

func (s *Service) GetDeviceInfo() (string, string, *dbus.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.props.GetMust(name, "Model").(string), s.props.GetMust(name, "FirmwareVersion").(string), nil
}

func (s *Service) StartCalibration() *dbus.Error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.calibrating {
		return dbus.NewError(name+".Busy", []any{"Calibration already running"})
	}
	if !s.connected || os.Getenv("DISPLAY") == "" {
		return dbus.NewError(name+".Unavailable", []any{"Tracker or display unavailable"})
	}
	s.calibrating = true
	s.change(map[string]any{"Calibrating": true})
	s.Requests <- struct{}{}
	return nil
}

// Le transizioni e i relativi segnali sono serializzati da mu.
func (s *Service) change(values map[string]any) {
	changed := make(map[string]dbus.Variant, len(values))
	for key, value := range values {
		s.props.SetMust(name, key, value)
		changed[key] = dbus.MakeVariant(value)
	}
	s.conn.Emit(path, "org.freedesktop.DBus.Properties.PropertiesChanged", name, changed, []string{})
}

func (s *Service) setPresence(value byte) {
	if value == s.presence {
		return
	}
	s.presence = value
	s.change(map[string]any{"Presence": value})
	s.conn.Emit(path, name+".PresenceChanged", value)
}

func (s *Service) Device(connected bool, id []string, applied bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if connected == s.connected {
		return
	}
	s.connected = connected
	var model, firmware string
	if connected && len(id) >= 4 {
		model, firmware = id[1], id[3]
	}
	signal := ".DeviceConnected"
	if !connected {
		s.setPresence(0)
		signal = ".DeviceDisconnected"
	}
	s.change(map[string]any{"Connected": connected, "Calibrated": connected && applied, "Model": model, "FirmwareVersion": firmware})
	s.conn.Emit(path, name+signal)
}

func (s *Service) Finished(ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calibrating = false
	s.change(map[string]any{"Calibrating": false})
	s.conn.Emit(path, name+".CalibrationFinished", ok)
}

func (s *Service) loop() {
	defer close(s.done)
	defer s.streams.close()
	for {
		select {
		case <-s.conn.Context().Done():
			s.Errors <- dbus.ErrClosed
			return
		case packet := <-s.samples:
			s.mu.Lock()
			if s.connected {
				s.setPresence(packet[124])
				s.streams.send(packet[:])
			}
			s.mu.Unlock()
		}
	}
}

func (s *Service) Write(g *gaze.Sample) error {
	var p [sink.PacketSize]byte
	sink.Marshal(&p, g)
	select {
	case s.samples <- p:
	default:
	}
	return nil
}

func (s *Service) Close() error {
	err := s.conn.Close()
	<-s.done
	return err
}
