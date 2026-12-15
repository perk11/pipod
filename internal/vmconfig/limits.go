// Package vmconfig validates VM limits shared by the CLI and global defaults.
package vmconfig

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Empty fields leave an existing VM's corresponding settings untouched.
type Limits struct {
	CPUs, Memory, Disk string
}

// Set accepts the same values from a flag and from the vm object in config.json.
func (l *Limits) Set(key, value string) error {
	switch key {
	case "cpus":
		if value == "all" {
			l.CPUs = value
			return nil
		}
		n, err := strconv.ParseUint(value, 10, 8)
		if err != nil || n == 0 {
			return fmt.Errorf("cpus must be all or an integer from 1 to 255, got %q", value)
		}
		l.CPUs = strconv.FormatUint(n, 10)
	case "memory", "disk":
		size := strings.ToUpper(value)
		number, unit := "", ""
		if len(size) > 1 {
			number, unit = size[:len(size)-1], size[len(size)-1:]
		}
		n, err := strconv.ParseUint(number, 10, 32)
		if err != nil || n == 0 || (unit != "M" && unit != "G") || (unit == "G" && n > math.MaxUint32/1024) {
			return fmt.Errorf("%s must be a positive size in MiB (M) or GiB (G), got %q", key, value)
		}
		size = strconv.FormatUint(n, 10) + unit
		if key == "memory" {
			l.Memory = size
		} else {
			l.Disk = size
		}
	default:
		return fmt.Errorf("unknown VM limit %q", key)
	}
	return nil
}

// ForCreate layers explicit flags over optional global and built-in defaults.
// Never apply these defaults during an ordinary restart or resize.
func (l Limits) ForCreate(data []byte) (Limits, error) {
	var config struct {
		VM map[string]json.RawMessage `json:"vm"`
	}
	if data != nil {
		if err := json.Unmarshal(data, &config); err != nil {
			return Limits{}, err
		}
	}
	var defaults Limits
	for key, raw := range config.VM {
		var value string
		if key == "cpus" && raw[0] != '"' {
			value = string(raw)
		} else if err := json.Unmarshal(raw, &value); err != nil {
			return Limits{}, fmt.Errorf("vm.%s: expected a string", key)
		}
		if err := defaults.Set(key, value); err != nil {
			return Limits{}, err
		}
	}
	return Limits{
		CPUs:   cmp.Or(l.CPUs, defaults.CPUs, "all"),
		Memory: cmp.Or(l.Memory, defaults.Memory, "8G"),
		Disk:   cmp.Or(l.Disk, defaults.Disk, "10G"),
	}, nil
}
