package main

import (
	"context"
	"errors"
	"io"
	"time"
)

const (
	fileMinLimitKiB = 32
	fileMaxLimitKiB = 8192
)

func validateDownloadLimit(limit int, size int64) error {
	if limit == 0 {
		return nil
	}
	if limit < fileMinLimitKiB || limit > fileMaxLimitKiB {
		return errors.New("download limit must be 0 (unlimited) or 32 to 8192 KiB/s")
	}
	// Leave time for opening, hashing a sending snapshot, and finalizing.
	if size > int64(limit)*1024*29*60 {
		return errors.New("file is too large for this limit and the transfer timeout; choose a higher limit")
	}
	return nil
}

type pacedFileWriter struct {
	ctx      context.Context
	dst      io.Writer
	bytesSec int64
	next     time.Time
}

func (w *pacedFileWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	// Wait before sending each small block. Do not bank unused bandwidth
	// while stalled or send an unrestricted burst at the start of a copy.
	now := time.Now()
	if w.next.Before(now) {
		w.next = now
	}
	w.next = w.next.Add(time.Second * time.Duration(len(p)) / time.Duration(w.bytesSec))
	timer := time.NewTimer(time.Until(w.next))
	defer timer.Stop()
	select {
	case <-timer.C:
		if err := w.ctx.Err(); err != nil {
			return 0, err
		}
		return w.dst.Write(p)
	case <-w.ctx.Done():
		return 0, w.ctx.Err()
	}
}

func copySharedFile(ctx context.Context, dst io.Writer, src io.Reader, size int64, limit int) (int64, error) {
	if limit == 0 {
		return io.CopyN(dst, src, size)
	}
	rate := int64(limit) * 1024
	// About 10ms of payload, with a ceiling for high limits. LimitedReader
	// plus the wrapper prevents an optimized copy bypassing the pacing.
	buf := make([]byte, min(rate/100, 64*1024))
	w := &pacedFileWriter{ctx: ctx, dst: dst, bytesSec: rate}
	return io.CopyBuffer(w, io.LimitReader(src, size), buf)
}
