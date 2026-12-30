package middleware

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/logtext"
)

const (
	defaultRequestLogBytes   = 16 << 20
	defaultRequestLogBody    = 64 << 10
	defaultRequestLogBatch   = 500
	defaultRequestLogFlush   = time.Second
	defaultRequestLogWrite   = 10 * time.Second
	defaultRequestLogClose   = 5 * time.Second
	maxRequestLogBackoff     = 30 * time.Second
	requestLogReportEvery    = time.Minute
	maxRequestLogText        = 4 << 10
	maxRequestLogError       = 500
	requestRecordFixedBytes  = 512
	requestRecordFieldsBytes = 64
)

// RequestRecord is what RequestLog keeps of one request.
type RequestRecord struct {
	// ID is of version 7 and the same each time the record is written: a Writer
	// that uses it as the key can write a batch again without doubles.
	ID       uuid.UUID
	Time     time.Time
	Duration time.Duration
	Method   string
	// Path is masked where a parameter of the route has a secret name, as in
	// /reset/:token.
	Path string
	// Query is the query string with the values of secret names masked.
	Query     string
	Route     string
	Status    int
	IP        string
	UserAgent string
	// RequestID is the X-Request-Id of the answer, as RequestID sets it.
	RequestID string
	// RequestBytes and ResponseBytes are the sizes of the bodies, -1 for a
	// stream.
	RequestBytes  int
	ResponseBytes int
	// RequestBody and ResponseBody are set with RequestLogConfig.Bodies, for
	// JSON and URL-encoded forms, with the values of secret names masked. Cut
	// says that a body was longer than MaxBody or broke off, so that it may not
	// be valid JSON.
	RequestBody     string
	RequestBodyCut  bool
	ResponseBody    string
	ResponseBodyCut bool
	// Fields are those of RequestLogConfig.Fields.
	Fields map[string]string
}

// RequestLogWriter stores records, as middleware/mongolog does in MongoDB.
//
// WriteRequests is called for one batch after another and must not change the
// records. After an error, or without an answer in WriteTimeout, the same batch
// comes again until it is written, so a record can arrive twice, with the same
// ID. Return RejectedRequests, which may be wrapped, for records that would fail
// each time.
type RequestLogWriter interface {
	WriteRequests(ctx context.Context, records []RequestRecord) error
}

// RejectedRequests is the error of a RequestLogWriter that stored a batch but
// for that many records, which are not written again.
type RejectedRequests int

func (n RejectedRequests) Error() string { return fmt.Sprintf("%d records rejected", int(n)) }

// RequestLogConfig configures NewRequestLog.
type RequestLogConfig struct {
	// Writer stores the records. NewRequestLog panics without one.
	Writer RequestLogWriter
	// Bodies keeps the bodies of requests and answers too. They often hold
	// personal data: name what must not be stored in Secrets, and see to who
	// can read the log. A program built with GOEXPERIMENT=nojsonv2 keeps no
	// JSON.
	Bodies bool
	// MaxBody is the longest body kept, 64 KiB by default. The rest is cut.
	MaxBody int
	// Secrets are names of JSON members, form fields, query and route parameters
	// whose values are never kept, besides those that are always masked, such as
	// password, access_token and api_key. Upper and lower case, "_" and "-" make no
	// difference. A secret inside a text, such as a password written into a
	// GraphQL query, is not seen: Skip those requests, or send variables.
	Secrets []string
	// Fields adds values of the app to a record, such as the user. It runs
	// after the handler.
	Fields func(c *core.Context) map[string]string
	// SkipPaths are request paths left out of the log, such as "/healthz".
	SkipPaths []string
	// Skip, when it returns true, leaves the request out of the log.
	Skip func(c *core.Context) bool
	// MaxBytes bounds the memory of records that wait, 16 MiB by default. While
	// it is used up new records are dropped and counted; a request never waits.
	MaxBytes int
	// BatchSize is the most records in one call of the Writer, 500 by default.
	BatchSize int
	// FlushEvery is how long a record waits for others at most, one second by
	// default.
	FlushEvery time.Duration
	// WriteTimeout bounds each call of the Writer, 10 seconds by default.
	WriteTimeout time.Duration
	// CloseTimeout is how long Close goes on writing, 5 seconds by default.
	CloseTimeout time.Duration
}

// RequestLogStats counts the records of a RequestLog.
type RequestLogStats struct {
	Written uint64
	Dropped uint64
	// Waiting is how many are in memory, WaitingBytes about how much they take.
	Waiting      int
	WaitingBytes int
}

// RequestLog hands a record of each request to a RequestLogWriter, in batches
// and behind the answers. Use its Middleware, and Close when the app stops:
//
//	requests := middleware.NewRequestLog(middleware.RequestLogConfig{Writer: w})
//	app.Use(requests.Middleware())
//	app.OnShutdown(requests.Close)
//
// It is for servers. A Cloudflare Worker may be stopped once a request is
// answered, and the records that wait are lost with it.
type RequestLog struct {
	conf      RequestLogConfig
	secrets   secretNames
	skipPaths map[string]struct{}

	mu       sync.Mutex
	queue    []RequestRecord
	waiting  int
	bytes    int
	written  uint64
	dropped  uint64
	reported uint64
	lastErr  error
	reportAt time.Time
	closed   bool

	some, full, closing chan struct{}
	done                chan struct{}
	ctx                 context.Context
	cancel              context.CancelFunc
	closeOnce           sync.Once
}

// NewRequestLog starts a RequestLog. It panics when cfg has no Writer.
func NewRequestLog(cfg RequestLogConfig) *RequestLog {
	if cfg.Writer == nil {
		panic("middleware: NewRequestLog needs a Writer")
	}
	orDefault(&cfg.MaxBody, defaultRequestLogBody)
	orDefault(&cfg.MaxBytes, defaultRequestLogBytes)
	orDefault(&cfg.BatchSize, defaultRequestLogBatch)
	orDefault(&cfg.FlushEvery, defaultRequestLogFlush)
	orDefault(&cfg.WriteTimeout, defaultRequestLogWrite)
	orDefault(&cfg.CloseTimeout, defaultRequestLogClose)
	l := &RequestLog{
		conf:      cfg,
		secrets:   newSecretNames(cfg.Secrets),
		skipPaths: make(map[string]struct{}, len(cfg.SkipPaths)),
		some:      make(chan struct{}, 1),
		full:      make(chan struct{}, 1),
		closing:   make(chan struct{}),
		done:      make(chan struct{}),
	}
	for _, p := range cfg.SkipPaths {
		l.skipPaths[p] = struct{}{}
	}
	l.ctx, l.cancel = context.WithCancel(context.Background())
	go l.run()
	return l
}

func orDefault[T int | time.Duration](v *T, def T) {
	if *v <= 0 {
		*v = def
	}
}

// Middleware records the requests that pass through it. Put it in front of
// what may answer a request itself, such as JWT, so that those are kept too.
func (l *RequestLog) Middleware() core.Middleware {
	return func(next core.Handler) core.Handler {
		return func(c *core.Context) (err error) {
			start := time.Now()
			done := false
			defer func() {
				if !done {
					l.record(c, start, core.StatusInternalServerError, true)
				}
			}()
			err = next(c)
			done = true
			c.AnswerError(err)
			l.record(c, start, c.RequestCtx.Response.StatusCode(), false)
			return err
		}
	}
}

// Stats says what became of the records so far.
func (l *RequestLog) Stats() RequestLogStats {
	l.mu.Lock()
	defer l.mu.Unlock()
	return RequestLogStats{Written: l.written, Dropped: l.dropped, Waiting: l.waiting, WaitingBytes: l.bytes}
}

// Close writes the records that wait, for CloseTimeout at most, and ends the
// log. Give it to App.OnShutdown, which runs it after the last request. What is
// still left then is dropped, and the standard log says how many. Records that
// come later are dropped.
func (l *RequestLog) Close() {
	l.closeOnce.Do(func() {
		l.mu.Lock()
		l.closed = true
		l.mu.Unlock()
		close(l.closing)
		stop := time.AfterFunc(l.conf.CloseTimeout, l.cancel)
		defer stop.Stop()
		<-l.done
		l.cancel()
		l.mu.Lock()
		l.drop(l.waiting)
		l.queue, l.waiting, l.bytes = nil, 0, 0
		l.reportAt = time.Time{}
		l.mu.Unlock()
		l.report()
	})
	<-l.done
}

func (l *RequestLog) record(c *core.Context, start time.Time, status int, panicked bool) {
	rc := c.RequestCtx
	if len(l.skipPaths) > 0 {
		if _, ok := l.skipPaths[string(rc.Path())]; ok {
			return
		}
	}
	if l.conf.Skip != nil && l.conf.Skip(c) {
		return
	}
	req, res := &rc.Request, &rc.Response
	r := RequestRecord{
		Time:          start,
		Duration:      time.Since(start),
		Method:        methodName(rc.Method()),
		Path:          shortString(l.secrets.path(string(rc.Path()), c.Params)),
		Query:         l.secrets.form(rc.URI().QueryString(), maxRequestLogText).text,
		Route:         c.Route,
		Status:        status,
		UserAgent:     shortText(rc.UserAgent()),
		RequestID:     shortText(res.Header.PeekCanonical(keyRequestID)),
		RequestBytes:  -1,
		ResponseBytes: -1,
	}
	if ip := c.ClientIP(); ip.IsValid() {
		r.IP = ip.String()
	}
	if !req.IsBodyStream() && len(req.Header.MultipartFormBoundary()) == 0 {
		body := req.Body()
		r.RequestBytes = len(body)
		if l.conf.Bodies && len(req.Header.ContentEncoding()) == 0 {
			kept := l.secrets.body(req.Header.ContentType(), body, l.conf.MaxBody)
			r.RequestBody, r.RequestBodyCut = kept.text, kept.cut
		}
	}
	if !panicked && !res.IsBodyStream() {
		body := res.Body()
		r.ResponseBytes = len(body)
		if l.conf.Bodies && len(res.Header.ContentEncoding()) == 0 {
			kept := l.secrets.body(res.Header.ContentType(), body, l.conf.MaxBody)
			r.ResponseBody, r.ResponseBodyCut = kept.text, kept.cut
		}
	}
	if l.conf.Fields != nil {
		for k, v := range l.conf.Fields(c) {
			if r.Fields == nil {
				r.Fields = make(map[string]string)
			}
			r.Fields[strings.Clone(k)] = strings.Clone(v)
		}
	}
	r.ID = uuid.NewV7()
	l.add(r)
}

func (r *RequestRecord) size() int {
	n := requestRecordFixedBytes + len(r.Method) + len(r.Path) + len(r.Query) + len(r.IP) + len(r.UserAgent) +
		len(r.RequestID) + len(r.RequestBody) + len(r.ResponseBody)
	for k, v := range r.Fields {
		n += requestRecordFieldsBytes + len(k) + len(v)
	}
	return n
}

func (l *RequestLog) add(r RequestRecord) {
	size := r.size()
	l.mu.Lock()
	if l.closed || l.bytes+size > l.conf.MaxBytes {
		l.drop(1)
		l.mu.Unlock()
		l.report()
		return
	}
	l.queue = append(l.queue, r)
	l.waiting++
	l.bytes += size
	n := len(l.queue)
	l.mu.Unlock()
	if n == 1 {
		signal(l.some)
	}
	if n == l.conf.BatchSize {
		signal(l.full)
	}
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (l *RequestLog) run() {
	defer close(l.done)
	for {
		select {
		case <-l.some:
		case <-l.closing:
			l.flush(1)
			return
		}
		for wait := time.After(l.conf.FlushEvery); wait != nil; {
			select {
			case <-l.full:
				l.flush(l.conf.BatchSize)
			case <-wait:
				wait = nil
			case <-l.closing:
				wait = nil
			}
		}
		l.flush(1)
	}
}

// flush writes until fewer than least records wait.
func (l *RequestLog) flush(least int) {
	for l.ctx.Err() == nil {
		l.mu.Lock()
		if len(l.queue) < least {
			l.mu.Unlock()
			return
		}
		batch := l.queue
		if n := l.conf.BatchSize; len(batch) > n {
			batch = slices.Clone(batch[:n])
			clear(l.queue[:n])
			l.queue = l.queue[n:]
		} else {
			l.queue = nil
		}
		l.mu.Unlock()
		l.write(batch)
	}
}

func (l *RequestLog) write(batch []RequestRecord) {
	bytes := 0
	for i := range batch {
		bytes += batch[i].size()
	}
	for backoff := time.Second; ; backoff = min(2*backoff, maxRequestLogBackoff) {
		// A little longer than the Writer has, whose own error says more.
		_, err := askStore(l.ctx, l.conf.WriteTimeout+l.conf.WriteTimeout/10, func(ctx context.Context) (struct{}, error) {
			ctx, cancel := context.WithTimeout(ctx, l.conf.WriteTimeout)
			defer cancel()
			return struct{}{}, l.conf.Writer.WriteRequests(ctx, batch)
		}, nil)
		var rejected RejectedRequests
		if err == nil || errors.As(err, &rejected) {
			n := min(max(int(rejected), 0), len(batch))
			l.mu.Lock()
			l.waiting -= len(batch)
			l.bytes -= bytes
			l.written += uint64(len(batch) - n)
			l.lastErr = err
			l.drop(n)
			l.mu.Unlock()
			l.report()
			return
		}
		l.mu.Lock()
		l.lastErr = err
		l.mu.Unlock()
		if l.ctx.Err() != nil {
			return
		}
		l.report()
		l.pause(backoff)
	}
}

// pause waits before a batch is tried again, a tenth as long once the log closes.
func (l *RequestLog) pause(d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return
	case <-l.closing:
	}
	last := time.NewTimer(min(d, time.Second) / 10)
	defer last.Stop()
	select {
	case <-last.C:
	case <-l.ctx.Done():
	}
}

// drop counts n records as lost. The caller holds the lock.
func (l *RequestLog) drop(n int) { l.dropped += uint64(n) }

// report tells the standard log about records that were dropped and about a
// Writer that fails, once a minute.
func (l *RequestLog) report() {
	l.mu.Lock()
	n, waiting, err := l.dropped-l.reported, l.waiting, l.lastErr
	if n == 0 && (err == nil || waiting == 0) || time.Now().Before(l.reportAt) {
		l.mu.Unlock()
		return
	}
	l.reported = l.dropped
	l.reportAt = time.Now().Add(requestLogReportEvery)
	l.mu.Unlock()
	if err == nil {
		log.Printf("goichi: request log: %d records dropped, more came than could be written", n)
		return
	}
	text := err.Error()
	log.Printf("goichi: request log: %d records dropped, %d wait: %s", n, waiting, logtext.Safe(text[:min(len(text), maxRequestLogError)]))
}

func shortText(b []byte) string {
	return strings.ToValidUTF8(string(b[:min(len(b), maxRequestLogText)]), "\uFFFD")
}

func shortString(s string) string {
	if len(s) > maxRequestLogText {
		s = strings.Clone(s[:maxRequestLogText])
	}
	return strings.ToValidUTF8(s, "\uFFFD")
}

func methodName(b []byte) string {
	for _, m := range [...]string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"} {
		if string(b) == m {
			return m
		}
	}
	return shortText(b)
}
