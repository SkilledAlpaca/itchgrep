package main

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The kernel must not take a whole tag list off the server's hands: the limits
// on heavy responses hold only while the write is waiting for the client.
func TestALargeResponseWaitsForAClientThatDoesNotRead(t *testing.T) {
	written := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, 2_400_000))
		close(written)
	}))
	srv.Config.ConnContext = limitSendBuffer
	srv.Start()
	defer srv.Close()

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.(*net.TCPConn).SetReadBuffer(16<<10))
	_, err = fmt.Fprint(conn, "GET / HTTP/1.1\r\nHost: test\r\n\r\n")
	require.NoError(t, err)

	select {
	case <-written:
		t.Fatal("the whole response went into the kernel's buffer")
	case <-time.After(500 * time.Millisecond):
	}
	require.NoError(t, conn.Close())
	select {
	case <-written:
	case <-time.After(5 * time.Second):
		t.Fatal("the write did not end when the client left")
	}
}
