package services

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"vetapp-backend/internal/config"
)

func TestScanUploadVerdicts(t *testing.T) {
	for _, tc := range []struct {
		name, verdict string
		want          error
	}{
		{"clean", "stream: OK", nil},
		{"blocked", "stream: synthetic FOUND", ErrUnsafeUpload},
		{"scanner-error", "stream: internal ERROR", ErrUploadScanUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()

			received := make(chan string, 1)
			go func() {
				defer close(received)
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				reader := bufio.NewReader(conn)
				command, err := reader.ReadString(0)
				if err != nil || command != "zINSTREAM\x00" {
					return
				}
				var content strings.Builder
				for {
					var size uint32
					if err := binary.Read(reader, binary.BigEndian, &size); err != nil {
						return
					}
					if size == 0 {
						break
					}
					if _, err := io.CopyN(&content, reader, int64(size)); err != nil {
						return
					}
				}
				received <- content.String()
				_, _ = io.WriteString(conn, tc.verdict+"\x00")
			}()

			storage := NewStorageService(&config.Config{AttachmentScannerAddr: listener.Addr().String()})
			if err := storage.ScanUpload(context.Background(), strings.NewReader("synthetic attachment")); !errors.Is(err, tc.want) {
				t.Fatalf("unexpected verdict %v", err)
			}
			if got := <-received; got != "synthetic attachment" {
				t.Fatal("file content did not reach the mock scanner")
			}
		})
	}
}
