package tui

import (
	"fmt"
	"net"
	"strings"
)

type lanInterface struct {
	name  string
	addrs []net.Addr
}

var virtualInterfacePrefixes = []string{"docker", "br-", "veth", "virbr", "vmnet", "vboxnet", "utun", "tun", "tailscale", "zt", "lo"}

func lanIPv4() string {
	if conn, err := net.Dial("udp4", "8.8.8.8:80"); err == nil {
		defer conn.Close()
		if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok && addr.IP.IsPrivate() {
			return addr.IP.String()
		}
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	var candidates []lanInterface
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		candidates = append(candidates, lanInterface{name: iface.Name, addrs: addrs})
	}
	return pickLANIPv4(candidates)
}

func pickLANIPv4(ifaces []lanInterface) string {
	for _, iface := range ifaces {
		if isVirtualInterface(iface.name) {
			continue
		}
		for _, addr := range iface.addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			if ip := ipNet.IP.To4(); ip != nil && ip.IsPrivate() {
				return ip.String()
			}
		}
	}
	return ""
}

func isVirtualInterface(name string) bool {
	for _, prefix := range virtualInterfacePrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func (m Model) apiAddressText() string {
	if m.lanIP == "" {
		return fmt.Sprintf("API :%d", m.serverPort)
	}
	return fmt.Sprintf("http://%s:%d", m.lanIP, m.serverPort)
}
