package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"

	"gopkg.in/yaml.v3"
)

// Config is the top-level application configuration.
type Config struct {
	Server  ServerConfig  `yaml:"server"`
	DataDir string        `yaml:"data_dir"`
	LogLevel string       `yaml:"log_level"`
	AdminPasswordHash string `yaml:"admin_password_hash"`
	Timezone string       `yaml:"timezone"`
	Checkin  CheckinConfig `yaml:"checkin"`
	Monitor  MonitorConfig `yaml:"monitor"`
}

// ServerConfig holds HTTP server settings.
type ServerConfig struct {
	Host string `yaml:"host"`
	Port int    `yaml:"port"`
}

// CheckinConfig holds automated check-in settings.
type CheckinConfig struct {
	Enabled  bool   `yaml:"enabled"`
	CronExpr string `yaml:"cron_expr"`
}

// MonitorConfig holds health-monitoring settings.
type MonitorConfig struct {
	Enabled       bool `yaml:"enabled"`
	IntervalSecs  int  `yaml:"interval_secs"`
}

// DefaultConfig returns a Config with sensible defaults.
func DefaultConfig() *Config {
	return &Config{
		Server: ServerConfig{
			Host: "127.0.0.1",
			Port: 8800,
		},
		DataDir:  "data",
		LogLevel: "info",
		Timezone: "Asia/Shanghai",
		Checkin: CheckinConfig{
			Enabled:  false,
			CronExpr: "0 8 * * *",
		},
		Monitor: MonitorConfig{
			Enabled:      true,
			IntervalSecs: 300,
		},
	}
}

// Load reads a YAML config file at path and returns the parsed Config.
// If the file does not exist, it writes a default config and returns it.
func Load(path string) (*Config, error) {
	cfg := DefaultConfig()

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			// Write defaults and return.
			if writeErr := writeDefault(path, cfg); writeErr != nil {
				return nil, fmt.Errorf("config: create default: %w", writeErr)
			}
			return cfg, nil
		}
		return nil, fmt.Errorf("config: read %s: %w", path, err)
	}

	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("config: parse %s: %w", path, err)
	}
	return cfg, nil
}

func writeDefault(path string, cfg *Config) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// Addr returns "host:port" for net.Listen.
func (c *Config) Addr() string {
	return net.JoinHostPort(c.Server.Host, strconv.Itoa(c.Server.Port))
}

// EnsureDataDir creates the data directory if it does not exist and verifies
// it is writable.
func (c *Config) EnsureDataDir() error {
	if err := os.MkdirAll(c.DataDir, 0o755); err != nil {
		return fmt.Errorf("config: create data dir %s: %w", c.DataDir, err)
	}
	// Verify writable by creating a temp file.
	tmp := filepath.Join(c.DataDir, ".write_test")
	f, err := os.Create(tmp)
	if err != nil {
		return fmt.Errorf("config: data dir %s not writable: %w", c.DataDir, err)
	}
	f.Close()
	os.Remove(tmp)
	return nil
}

// CheckPort verifies that the configured address is available.
func (c *Config) CheckPort() error {
	ln, err := net.Listen("tcp", c.Addr())
	if err != nil {
		return fmt.Errorf("config: port %d unavailable on %s: %w", c.Server.Port, c.Server.Host, err)
	}
	ln.Close()
	return nil
}
