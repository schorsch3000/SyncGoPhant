// Package ftpx uploads files via FTP. sgp uses it only to install or
// repair the PHP helper; syncing itself always goes through the helper.
package ftpx

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"path"
	"strconv"
	"time"

	"github.com/jlaffaye/ftp"
)

// Config describes an FTP account.
type Config struct {
	Host     string `yaml:"host"`
	Port     int    `yaml:"port,omitempty"`
	User     string `yaml:"user"`
	TLS      string `yaml:"tls,omitempty"` // explicit (default) | implicit | none
	Dir      string `yaml:"dir,omitempty"` // directory of the helper on the FTP server
	Insecure bool   `yaml:"insecure_skip_verify,omitempty"`
}

// Upload stores data as dir/name, via a temporary name and a rename so the
// web server never sees a half-written file.
func Upload(ctx context.Context, c Config, password, name string, data []byte) error {
	port := c.Port
	opts := []ftp.DialOption{ftp.DialWithContext(ctx), ftp.DialWithTimeout(30 * time.Second)}
	tlsCfg := &tls.Config{ServerName: c.Host, InsecureSkipVerify: c.Insecure}
	switch c.TLS {
	case "", "explicit":
		opts = append(opts, ftp.DialWithExplicitTLS(tlsCfg))
		if port == 0 {
			port = 21
		}
	case "implicit":
		opts = append(opts, ftp.DialWithTLS(tlsCfg))
		if port == 0 {
			port = 990
		}
	case "none":
		if port == 0 {
			port = 21
		}
	default:
		return fmt.Errorf("ftp.tls: unknown value %q (explicit, implicit, none)", c.TLS)
	}
	conn, err := ftp.Dial(net.JoinHostPort(c.Host, strconv.Itoa(port)), opts...)
	if err != nil {
		return fmt.Errorf("ftp connect: %w", err)
	}
	defer conn.Quit()
	if err := conn.Login(c.User, password); err != nil {
		return fmt.Errorf("ftp login: %w", err)
	}
	if c.Dir != "" {
		if err := conn.ChangeDir(c.Dir); err != nil {
			return fmt.Errorf("ftp cd %s: %w", c.Dir, err)
		}
	}
	tmp := "." + path.Base(name) + ".sgp-upload"
	if err := conn.Stor(tmp, bytes.NewReader(data)); err != nil {
		return fmt.Errorf("ftp upload: %w", err)
	}
	if err := conn.Rename(tmp, name); err != nil {
		conn.Delete(tmp)
		return fmt.Errorf("ftp rename: %w", err)
	}
	return nil
}
