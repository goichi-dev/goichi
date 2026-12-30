// Package mongolog writes the records of goichi's RequestLog to MongoDB.
//
//	client, err := mongo.Connect(options.Client().ApplyURI(uri))
//	...
//	calls := client.Database("app").Collection("requests")
//	requests := middleware.NewRequestLog(middleware.RequestLogConfig{
//		Writer: mongolog.New(calls),
//	})
//	app.Use(requests.Middleware())
//	app.OnShutdown(requests.Close, func() {
//		_ = client.Disconnect(context.Background())
//	})
//
// Each record is one document. Its _id is the ID of the record, so a batch that
// is written again after a lost answer or a failover leaves no doubles. Bodies are
// stored as text, never as documents: what a client sent does not become a
// field or an operator in the database.
//
// Records are kept for ever unless KeepFor was called.
//
// It needs MongoDB 4.4 or later. There a write counts before another member of the
// replica set has it, and the last records are lost with a primary that dies: set
// writeconcern.Majority on the client, the default from MongoDB 5.0 on.
package mongolog

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/goichi-dev/goichi/middleware"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	maxDocument         = 16 << 20
	codeDuplicate       = 11000
	codeOptionsConflict = 85
)

type document struct {
	ID              bson.Binary       `bson:"_id"`
	Time            time.Time         `bson:"time"`
	DurationMS      float64           `bson:"duration_ms"`
	Method          string            `bson:"method"`
	Path            string            `bson:"path"`
	Query           string            `bson:"query,omitempty"`
	Route           string            `bson:"route,omitempty"`
	Status          int               `bson:"status"`
	IP              string            `bson:"ip,omitempty"`
	UserAgent       string            `bson:"user_agent,omitempty"`
	RequestID       string            `bson:"request_id,omitempty"`
	RequestBytes    int               `bson:"request_bytes"`
	ResponseBytes   int               `bson:"response_bytes"`
	RequestBody     string            `bson:"request_body,omitempty"`
	RequestBodyCut  bool              `bson:"request_body_cut,omitempty"`
	ResponseBody    string            `bson:"response_body,omitempty"`
	ResponseBodyCut bool              `bson:"response_body_cut,omitempty"`
	Fields          map[string]string `bson:"fields,omitempty"`
}

// Writer implements goichi's middleware.RequestLogWriter on a collection.
type Writer struct {
	coll *mongo.Collection
}

// New returns a Writer that adds to coll, with the write concern of coll.
func New(coll *mongo.Collection) *Writer { return &Writer{coll: coll} }

// KeepFor has MongoDB delete records older than age, through an index on time
// that it creates, or changes when it has another age. Call it once at the
// start of the app. MongoDB looks for them once a minute.
func (w *Writer) KeepFor(ctx context.Context, age time.Duration) error {
	seconds := int64(age / time.Second)
	if seconds < 1 || seconds > math.MaxInt32 {
		return fmt.Errorf("mongolog: records cannot be kept for %s", age)
	}
	name := w.coll.Name() + "_time_idx"
	_, err := w.coll.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "time", Value: 1}},
		Options: options.Index().SetName(name).SetExpireAfterSeconds(int32(seconds)),
	})
	var se mongo.ServerError
	if errors.As(err, &se) && se.HasErrorCode(codeOptionsConflict) {
		err = w.coll.Database().RunCommand(ctx, bson.D{
			{Key: "collMod", Value: w.coll.Name()},
			{Key: "index", Value: bson.D{{Key: "name", Value: name}, {Key: "expireAfterSeconds", Value: seconds}}},
		}).Err()
	}
	if err != nil {
		return fmt.Errorf("mongolog: %w", err)
	}
	return nil
}

// WriteRequests inserts records. A record that is there already counts as
// written; one that MongoDB refuses, as a validator of the collection does, is
// reported as rejected.
func (w *Writer) WriteRequests(ctx context.Context, records []middleware.RequestRecord) error {
	docs := make([]bson.Raw, 0, len(records))
	rejected := 0
	var reason error
	for i := range records {
		doc, err := encode(&records[i])
		if err != nil {
			rejected, reason = rejected+1, err
			continue
		}
		docs = append(docs, doc)
	}
	if len(docs) > 0 {
		_, err := w.coll.InsertMany(ctx, docs, options.InsertMany().SetOrdered(false))
		var failed mongo.BulkWriteException
		if err != nil && (!errors.As(err, &failed) || failed.WriteConcernError != nil) {
			return err
		}
		for _, e := range failed.WriteErrors {
			if !alreadyThere(e.WriteError) {
				rejected, reason = rejected+1, e.WriteError
			}
		}
	}
	if rejected > 0 {
		return fmt.Errorf("%w: %w", middleware.RejectedRequests(rejected), reason)
	}
	return nil
}

// alreadyThere tells a record written before from one that another unique index
// of the collection refuses.
func alreadyThere(e mongo.WriteError) bool {
	if e.Code != codeDuplicate {
		return false
	}
	_, err := e.Raw.LookupErr("keyPattern", "_id")
	return err == nil
}

func encode(r *middleware.RequestRecord) (bson.Raw, error) {
	b, err := bson.Marshal(document{
		ID:              bson.Binary{Subtype: bson.TypeBinaryUUID, Data: r.ID[:]},
		Time:            r.Time,
		DurationMS:      float64(r.Duration.Microseconds()) / 1000,
		Method:          r.Method,
		Path:            r.Path,
		Query:           r.Query,
		Route:           r.Route,
		Status:          r.Status,
		IP:              r.IP,
		UserAgent:       r.UserAgent,
		RequestID:       r.RequestID,
		RequestBytes:    r.RequestBytes,
		ResponseBytes:   r.ResponseBytes,
		RequestBody:     r.RequestBody,
		RequestBodyCut:  r.RequestBodyCut,
		ResponseBody:    r.ResponseBody,
		ResponseBodyCut: r.ResponseBodyCut,
		Fields:          r.Fields,
	})
	if err != nil {
		return nil, err
	}
	if len(b) > maxDocument {
		return nil, fmt.Errorf("a record of %d bytes is larger than a document can be", len(b))
	}
	return b, nil
}
