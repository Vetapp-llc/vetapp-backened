package services

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"time"
)

var (
	ErrUnsafeUpload          = errors.New("attachment failed safety scan")
	ErrUploadScanUnavailable = errors.New("attachment scanner unavailable")
)

// ScanUpload sends the bounded attachment stream to a private ClamAV
// daemon before it can be placed in the user-accessible bucket.
func (s *StorageService) ScanUpload(ctx context.Context, content io.Reader) error {
	if s.cfg.AttachmentScannerAddr == "" {
		return nil
	}
	dialer := net.Dialer{Timeout: 3 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", s.cfg.AttachmentScannerAddr)
	if err != nil {
		return ErrUploadScanUnavailable
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))

	stream := bufio.NewWriter(conn)
	if _, err = stream.WriteString("zINSTREAM\x00"); err != nil {
		return ErrUploadScanUnavailable
	}
	content = io.LimitReader(content, MaxUploadBytes+1)
	buf := make([]byte, 32<<10)
	for {
		n, readErr := content.Read(buf)
		if n > 0 {
			if err := binary.Write(stream, binary.BigEndian, uint32(n)); err != nil {
				return ErrUploadScanUnavailable
			}
			if _, err := stream.Write(buf[:n]); err != nil {
				return ErrUploadScanUnavailable
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return ErrUploadScanUnavailable
		}
	}
	if err := binary.Write(stream, binary.BigEndian, uint32(0)); err != nil {
		return ErrUploadScanUnavailable
	}
	if err := stream.Flush(); err != nil {
		return ErrUploadScanUnavailable
	}

	reply, err := bufio.NewReader(io.LimitReader(conn, 1024)).ReadString(0)
	if err != nil {
		return ErrUploadScanUnavailable
	}
	switch reply = strings.TrimSuffix(reply, "\x00"); {
	case reply == "stream: OK":
		return nil
	case strings.HasSuffix(reply, " FOUND"):
		return ErrUnsafeUpload
	default:
		return ErrUploadScanUnavailable
	}
}
