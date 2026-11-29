package avroschema_test

import (
	"errors"
	"fmt"
	"testing/fstest"

	"github.com/GolfRider/avro-git-registry/avroschema"
)

// schemas stands in for a schema repo; production code uses embed.FS or
// os.DirFS.
var schemas = fstest.MapFS{
	"orders/OrderPlaced/OrderPlaced-1.0.avsc": {Data: []byte(`{
		"type": "record", "name": "OrderPlaced", "namespace": "com.example.orders.v1",
		"eventType": "ORDER.PLACED",
		"fields": [{"name": "orderId", "type": "string"}]}`)},
	"orders/OrderPlaced/OrderPlaced-1.1.avsc": {Data: []byte(`{
		"type": "record", "name": "OrderPlaced", "namespace": "com.example.orders.v1",
		"eventType": "ORDER.PLACED",
		"fields": [{"name": "orderId", "type": "string"},
		           {"name": "note", "type": ["null", "string"], "default": null}]}`)},
}

func ExampleLoad() {
	set, err := avroschema.Load(schemas, avroschema.Config{})
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, s := range set.All() {
		fmt.Println(s.EventName, s.Version, s.Fingerprint)
	}
	// Output:
	// OrderPlaced 1.0 8a67275c47a0a57c
	// OrderPlaced 1.1 56acc85ad88e0a09
}

func ExampleLoad_violations() {
	bad := fstest.MapFS{
		"orders/OrderPlaced/OrderPlaced-1.0.avsc": {Data: []byte(`{
			"type": "record", "name": "OrderPlaced", "namespace": "com.example.orders.v2",
			"fields": [{"name": "orderId", "type": "string"}]}`)},
	}
	_, err := avroschema.Load(bad, avroschema.Config{})
	var le *avroschema.LoadError
	if errors.As(err, &le) {
		for _, v := range le.Violations {
			fmt.Println(v)
		}
	}
	// Output:
	// L5  orders/OrderPlaced/OrderPlaced-1.0.avsc  namespace "com.example.orders.v2" must be <namespace>.v1
	// L6  orders/OrderPlaced/OrderPlaced-1.0.avsc  attribute "eventType" must be a non-empty string
}

func ExampleEncoder_Append() {
	set, _ := avroschema.Load(schemas, avroschema.Config{})
	enc := avroschema.NewEncoder(set, avroschema.Options{})

	msg, err := enc.Append(nil, "OrderPlaced", avroschema.Version{Major: 1, Minor: 1},
		map[string]any{"orderId": "o-42", "note": "gift"})
	fmt.Printf("% x %v\n", msg, err)

	// A misspelled field is rejected instead of silently becoming its default.
	_, err = enc.Append(nil, "OrderPlaced", avroschema.Version{Major: 1, Minor: 1},
		map[string]any{"orderId": "o-42", "nte": "gift"})
	fmt.Println(errors.Is(err, avroschema.ErrUnknownField))
	// Output:
	// c3 01 09 0a 8e d8 5a c8 ac 56 08 6f 2d 34 32 02 08 67 69 66 74 <nil>
	// true
}

func ExampleDecoder_Decode() {
	set, _ := avroschema.Load(schemas, avroschema.Config{})
	enc := avroschema.NewEncoder(set, avroschema.Options{})
	dec := avroschema.NewDecoder(set, avroschema.Options{})

	msg, _ := enc.Append(nil, "OrderPlaced", avroschema.Version{Major: 1, Minor: 0},
		map[string]any{"orderId": "o-42"})
	schema, value, err := dec.Decode(msg)
	fmt.Println(schema.EventName, schema.Version, value["orderId"], err)

	// Bare Avro without the header: rejected with a reason for the DLQ.
	_, _, err = dec.Decode([]byte{0x08, 'o', '-', '4', '2'})
	var de *avroschema.DecodeError
	if errors.As(err, &de) {
		fmt.Println(de.Reason)
	}
	// Output:
	// OrderPlaced 1.0 o-42 <nil>
	// not_single_object
}
