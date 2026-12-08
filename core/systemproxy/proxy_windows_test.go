//go:build windows

package systemproxy

import (
	"io"
	"net"
	"testing"
)

func TestCheckSOCKS(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reply   []byte
		wantErr bool
	}{{"available", []byte{5, 0}, false}, {"unsupported", []byte{5, 255}, true}} {
		t.Run(tc.name, func(t *testing.T) {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			done := make(chan struct{})
			go func() {
				defer close(done)
				c, e := l.Accept()
				if e != nil {
					return
				}
				defer c.Close()
				var b [3]byte
				if _, e = io.ReadFull(c, b[:]); e != nil {
					return
				}
				_, _ = c.Write(tc.reply)
			}()
			err = checkSOCKS(l.Addr().String())
			<-done
			if (err != nil) != tc.wantErr {
				t.Fatalf("checkSOCKS error=%v, wantErr=%v", err, tc.wantErr)
			}
		})
	}
}
