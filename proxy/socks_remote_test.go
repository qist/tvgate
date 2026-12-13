package proxy

import (
	"bufio"
	"context"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/qist/tvgate/config"
)

// TestSocks5RemoteResolveKeepsHostname 验证 resolve: remote 时 SOCKS5 请求
// 携带的是域名（ATYP=3），而不是本地解析后的 IP。
func TestSocks5RemoteResolveKeepsHostname(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	got := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)

		// greeting: VER, NMETHODS, METHODS
		hdr := make([]byte, 2)
		if _, err := io.ReadFull(br, hdr); err != nil {
			return
		}
		methods := make([]byte, int(hdr[1]))
		if _, err := io.ReadFull(br, methods); err != nil {
			return
		}
		if _, err := conn.Write([]byte{5, 0}); err != nil {
			return
		}

		// request: VER, CMD, RSV, ATYP, ADDR, PORT
		req := make([]byte, 4)
		if _, err := io.ReadFull(br, req); err != nil {
			return
		}
		var host string
		switch req[3] {
		case 1:
			b := make([]byte, 4)
			if _, err := io.ReadFull(br, b); err != nil {
				return
			}
			host = net.IP(b).String()
		case 3:
			l, err := br.ReadByte()
			if err != nil {
				return
			}
			b := make([]byte, int(l))
			if _, err := io.ReadFull(br, b); err != nil {
				return
			}
			host = string(b)
		case 4:
			b := make([]byte, 16)
			if _, err := io.ReadFull(br, b); err != nil {
				return
			}
			host = net.IP(b).String()
		default:
			return
		}
		port := make([]byte, 2)
		if _, err := io.ReadFull(br, port); err != nil {
			return
		}
		got <- host

		// reply success: VER, REP, RSV, ATYP=IPv4, BND.ADDR, BND.PORT
		_, _ = conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	}()

	host, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	d, err := CreateProxyDialer(config.ProxyConfig{
		Type:    "socks5",
		Server:  host,
		Port:    port,
		Resolve: "remote",
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// 连接成功后 fake SOCKS 服务器不转发数据，这里只关心握手里的目标地址。
	_, _ = d.DialContext(ctx, "tcp", "live2.example.com:80")

	select {
	case gotHost := <-got:
		if gotHost != "live2.example.com" {
			t.Fatalf("SOCKS5 请求目标 = %q，期望域名 live2.example.com（说明被本地解析成了 IP）", gotHost)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SOCKS5 服务器未收到请求")
	}
}
