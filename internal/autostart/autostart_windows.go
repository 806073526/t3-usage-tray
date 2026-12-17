package autostart

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows/registry"
)

const runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`

type RegistryAutoStart struct {
	Name string
	Path string
}

func New(name string) (*RegistryAutoStart, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("获取程序路径失败：%w", err)
	}
	return &RegistryAutoStart{Name: name, Path: exe}, nil
}

func (r *RegistryAutoStart) Enabled() (bool, error) {
	if r == nil {
		return false, nil
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer key.Close()
	value, _, err := key.GetStringValue(r.Name)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return strings.EqualFold(strings.Trim(value, `"`), r.Path), nil
}

func (r *RegistryAutoStart) SetEnabled(enabled bool) error {
	if r == nil {
		return nil
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	if !enabled {
		if err := key.DeleteValue(r.Name); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return err
		}
		return nil
	}
	quoted := `"` + strings.ReplaceAll(r.Path, `"`, `""`) + `"`
	return key.SetStringValue(r.Name, quoted)
}
