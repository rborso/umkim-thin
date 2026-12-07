package accountmail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

// FileConfig is the on-disk smtp.json format used by the console Email tab.
type FileConfig struct {
	Address       string `json:"address"`
	From          string `json:"from"`
	Username      string `json:"username"`
	Password      string `json:"password"`
	TestRecipient string `json:"testRecipient"`
}

// LoadFile reads one operator-owned smtp.json. Errors never include values.
func LoadFile(path string) (FileConfig, error) {
	const maxSize = 16 << 10
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return FileConfig{}, os.ErrNotExist
	}
	if err != nil {
		return FileConfig{}, fmt.Errorf("cannot read the SMTP configuration")
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil || len(data) > maxSize {
		return FileConfig{}, fmt.Errorf("cannot read the SMTP configuration")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var cfg FileConfig
	if err := d.Decode(&cfg); err != nil || d.Decode(new(any)) != io.EOF {
		return FileConfig{}, fmt.Errorf("SMTP configuration must be a single JSON object with the documented keys")
	}
	return cfg, nil
}

// Sender validates the loaded file and returns a usable SMTP sender.
func (c FileConfig) Sender() (*SMTP, error) {
	return NewSMTP(Config{Address: c.Address, From: c.From, Username: c.Username, Password: c.Password})
}

// Sink writes messages to a directory instead of sending them. Tests only.
type Sink struct {
	Dir  string
	From string
}

func (s *Sink) Send(_ context.Context, to string, message Message) error {
	f, err := os.CreateTemp(s.Dir, "mail-*.eml")
	if err != nil {
		return fmt.Errorf("writing test message")
	}
	deferred := func() { _ = f.Close() }
	_, writeErr := fmt.Fprintf(f, "From: %s\r\nTo: %s\r\nSubject: %s\r\n\r\n%s", s.From, to, message.Subject, message.Body)
	if writeErr != nil {
		deferred()
		return fmt.Errorf("writing test message")
	}
	return f.Close()
}
