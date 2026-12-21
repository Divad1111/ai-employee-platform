package workergrpc

import (
	"net"
	"testing"
)

func TestAddressAllowed(t *testing.T) {
	if addressAllowed(&net.TCPAddr{IP: net.ParseIP("192.0.2.1")}, nil) ||
		!addressAllowed(&net.TCPAddr{IP: net.ParseIP("::1")}, nil) || addressAllowed(nil, nil) {
		t.Fatal("未指定来源时仅允许回环")
	}
	_, network, err := net.ParseCIDR("192.168.4.0/24")
	if err != nil {
		t.Fatal(err)
	}
	if !addressAllowed(&net.TCPAddr{IP: net.ParseIP("192.168.4.25")}, []*net.IPNet{network}) {
		t.Fatal("允许网段内的工作站地址应通过")
	}
	if addressAllowed(&net.TCPAddr{IP: net.ParseIP("192.168.5.25")}, []*net.IPNet{network}) {
		t.Fatal("网段外的地址不应通过")
	}
}
