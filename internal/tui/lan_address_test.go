package tui

import (
	"net"
	"testing"
)

func ipNet(cidr string) net.Addr {
	ip, network, _ := net.ParseCIDR(cidr)
	network.IP = ip
	return network
}

func TestPickLANIPv4(t *testing.T) {
	ifaces := []lanInterface{
		{name: "docker0", addrs: []net.Addr{ipNet("172.17.0.1/16")}},
		{name: "eth0", addrs: []net.Addr{ipNet("fe80::1/64"), ipNet("8.8.4.4/24"), ipNet("192.168.1.109/24")}},
		{name: "wlan0", addrs: []net.Addr{ipNet("10.0.0.5/24")}},
	}
	if got := pickLANIPv4(ifaces); got != "192.168.1.109" {
		t.Fatalf("got %q, want 192.168.1.109", got)
	}
	if got := pickLANIPv4(ifaces[:1]); got != "" {
		t.Fatalf("got %q, want empty for virtual-only interfaces", got)
	}
}

func TestBottomBarShowsLANAddress(t *testing.T) {
	m := Model{serverPort: 5445, lanIP: "192.168.1.109"}
	if got := m.apiAddressText(); got != "http://192.168.1.109:5445" {
		t.Fatalf("got %q", got)
	}
	m.lanIP = ""
	if got := m.apiAddressText(); got != "API :5445" {
		t.Fatalf("got %q", got)
	}
}
