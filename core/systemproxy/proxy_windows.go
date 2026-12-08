//go:build windows

// Example only: restore cannot be guaranteed after crash, kill, or power loss.
package systemproxy

import (
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const path = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`
const settingsChanged, refresh = 39, 37

var internetSetOption = windows.NewLazySystemDLL("wininet.dll").NewProc("InternetSetOptionW")

type intValue struct {
	present bool
	value   uint64
}
type stringValue struct {
	present bool
	value   string
	typ     uint32
}
type snapshot struct {
	enabled intValue
	server  stringValue
}

func getInt(k registry.Key, name string) (intValue, error) {
	n, typ, err := k.GetIntegerValue(name)
	if errors.Is(err, registry.ErrNotExist) {
		return intValue{}, nil
	}
	if err != nil {
		return intValue{}, err
	}
	if typ != registry.DWORD {
		return intValue{}, fmt.Errorf("%s is not DWORD", name)
	}
	return intValue{true, n}, nil
}
func getString(k registry.Key, name string) (stringValue, error) {
	s, typ, err := k.GetStringValue(name)
	if errors.Is(err, registry.ErrNotExist) {
		return stringValue{}, nil
	}
	if err != nil {
		return stringValue{}, err
	}
	if typ != registry.SZ && typ != registry.EXPAND_SZ {
		return stringValue{}, fmt.Errorf("unsupported type: %s", name)
	}
	return stringValue{true, s, typ}, nil
}
func remove(k registry.Key, name string) error {
	err := k.DeleteValue(name)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	return err
}
func putInt(k registry.Key, name string, x intValue) error {
	if !x.present {
		return remove(k, name)
	}
	return k.SetDWordValue(name, uint32(x.value))
}
func putString(k registry.Key, name string, x stringValue) error {
	if !x.present {
		return remove(k, name)
	}
	if x.typ == registry.EXPAND_SZ {
		return k.SetExpandStringValue(name, x.value)
	}
	return k.SetStringValue(name, x.value)
}
func notify() error {
	for _, option := range []uintptr{settingsChanged, refresh} {
		ok, _, e := internetSetOption.Call(0, option, 0, 0)
		if ok == 0 {
			return fmt.Errorf("InternetSetOption(%d): %v", option, e)
		}
	}
	return nil
}

// Checks only the local SOCKS greeting; it does not verify the remote tunnel.
func checkSOCKS(addr string) error {
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	if err = c.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return err
	}
	if _, err = c.Write([]byte{5, 1, 0}); err != nil {
		return err
	}
	var response [2]byte
	if _, err = io.ReadFull(c, response[:]); err != nil {
		return err
	}
	if response != [2]byte{5, 0} {
		return errors.New("local SOCKS does not accept no-auth")
	}
	return nil
}

// Install switches the current user's WinINet proxy only after the local
// listener accepts a SOCKS5 handshake. The returned function restores the
// previous values on clean shutdown if another application has not changed them.
func Install(addr string) (func() error, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" || port == "" || port == "0" {
		return nil, errors.New("system proxy requires a fixed 127.0.0.1 SOCKS address")
	}
	proxy := "socks=" + addr
	if err := checkSOCKS(addr); err != nil {
		return nil, fmt.Errorf("SOCKS unavailable: %w", err)
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, path, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return nil, err
	}
	defer k.Close()
	pac, err := getString(k, "AutoConfigURL")
	if err != nil {
		return nil, err
	}
	auto, err := getInt(k, "AutoDetect")
	if err != nil {
		return nil, err
	}
	if (pac.present && pac.value != "") || (auto.present && auto.value != 0) {
		return nil, errors.New("PAC/WPAD enabled: refusing to override")
	}
	var old snapshot
	old.enabled, err = getInt(k, "ProxyEnable")
	if err != nil {
		return nil, err
	}
	old.server, err = getString(k, "ProxyServer")
	if err != nil {
		return nil, err
	}
	if err = k.SetStringValue("ProxyServer", proxy); err != nil {
		return nil, err
	}
	if err = k.SetDWordValue("ProxyEnable", 1); err != nil {
		return nil, errors.Join(err, putString(k, "ProxyServer", old.server), notify())
	}
	restore := func() error {
		k, e := registry.OpenKey(registry.CURRENT_USER, path, registry.QUERY_VALUE|registry.SET_VALUE)
		if e != nil {
			return e
		}
		defer k.Close()
		enabled, e := getInt(k, "ProxyEnable")
		if e != nil {
			return e
		}
		server, e := getString(k, "ProxyServer")
		if e != nil {
			return e
		}
		if !enabled.present || enabled.value != 1 || !server.present || server.value != proxy || server.typ != registry.SZ {
			return errors.New("proxy settings changed externally; not restoring")
		}
		return errors.Join(putInt(k, "ProxyEnable", old.enabled), putString(k, "ProxyServer", old.server), notify())
	}
	if err = notify(); err != nil {
		return nil, errors.Join(err, restore())
	}
	return restore, nil
}
