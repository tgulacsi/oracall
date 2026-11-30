// Copyright 2017, 2026 Tamás Gulácsi
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package orasrv

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/UNO-SOFT/w3ctrace"
	"github.com/UNO-SOFT/zlog/v2"
	"github.com/UNO-SOFT/zlog/v2/slog"
	"github.com/containerd/ttrpc"
	"github.com/oklog/ulid/v2"
	"github.com/tgulacsi/go/iohlp"
	oracall "github.com/tgulacsi/oracall/lib"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

//go:generate go tool buf generate

//go:embed tag.proto
var TagProto []byte

var Timeout = DefaultTimeout

const DefaultTimeout = time.Hour

func FromContext(ctx context.Context) *slog.Logger { return oracall.FromContext(ctx) }
func WithContext(ctx context.Context, logger *slog.Logger) context.Context {
	return oracall.WithContext(ctx, logger)
}
func NewT(t *testing.T) *slog.Logger { return zlog.NewT(t).SLog() }

// BeginCall applies the same request policy to unary and cursor methods.
// The generated handler calls finish once, after the final send or database error.
func BeginCall(ctx context.Context, logger *slog.Logger, method string, req any) (context.Context, func(any, error) error) {
	cancel := context.CancelFunc(func() {})
	if Timeout != 0 {
		ctx, cancel = context.WithTimeout(ctx, Timeout)
	}
	if md, ok := ttrpc.GetMetadata(ctx); ok {
		values, _ := md.Get("traceparent")
		for _, v := range values {
			if tr, err := w3ctrace.ParseString(v); err == nil {
				ctx = w3ctrace.NewContext(ctx, tr)
				break
			}
		}
	}
	ctx = ContextWithReqID(ctx, ContextGetReqID(ctx))
	if lgr := FromContext(ctx); lgr != nil {
		logger = lgr
	}
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("reqID", ContextGetReqID(ctx), "method", method)
	ctx = WithContext(zlog.NewSContext(ctx, logger), logger)
	body := &iohlp.HeadTailKeeper{Limit: 1024}
	enc := json.NewEncoder(body)
	_ = enc.Encode(req)
	if r := reflect.ValueOf(req); r.Kind() == reflect.Pointer && r.Elem().Kind() == reflect.Struct {
		if f := r.Elem().FieldByName("PArgsHidden"); f.Kind() == reflect.String && f.CanSet() {
			f.SetString(body.String())
		}
	}
	request := StripJSON(body.String(), "p_jelszo")
	logger.DebugContext(ctx, "received", "request", request)
	start := time.Now()
	return ctx, func(res any, err error) error {
		defer cancel()
		body.Reset()
		_ = enc.Encode(res)
		level := slog.LevelInfo
		if err != nil {
			level = slog.LevelError
			logger = logger.With("request", request)
		}
		logger.Log(ctx, level, "handled", "response", body.String(), "dur", time.Since(start), "error", err)
		return StatusError(err)
	}
}

func StatusError(err error) error {
	if err == nil {
		return nil
	}
	var code codes.Code
	var sc interface {
		Code() codes.Code
	}
	if errors.Is(err, oracall.ErrInvalidArgument) {
		code = codes.InvalidArgument
	} else if errors.As(err, &sc) && sc != nil {
		code = sc.Code()
	}
	if code == 0 {
		return err
	}
	return status.New(code, err.Error()).Err()
}

type reqIDCtxKey struct{}

func ContextWithReqID(ctx context.Context, reqID string) context.Context {
	if reqID == "" {
		if tr := w3ctrace.FromContext(ctx); tr.IsValid() {
			reqID = tr.ShortString()
		} else {
			reqID = NewULID()
		}
	}
	return context.WithValue(ctx, reqIDCtxKey{}, reqID)
}
func ContextGetReqID(ctx context.Context) string {
	if reqID, ok := ctx.Value(reqIDCtxKey{}).(string); ok {
		return reqID
	} else if tr := w3ctrace.FromContext(ctx); tr.IsValid() {
		return tr.ShortString()
	}
	return NewULID()
}
func NewULID() string {
	return ulid.MustNew(ulid.Now(), ulid.DefaultEntropy()).String()
}

// StripJSON strips the given json tag's value (replaces with stars).
// It's a poor man's password leak plug.
func StripJSON(s, k string) string {
	if i := strings.Index(s, `"`+k+`":"`); i >= 0 {
		off := i + 1 + len(k) + 3
		if j := strings.IndexByte(s[off:], '"'); j >= 0 {
			return s[:off] + strings.Repeat("*", j) + s[off+j:]
		}
	}
	return s
}
