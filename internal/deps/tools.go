//go:build tools

// Package deps pins modules that later OPERATION_DYNAMO tasks import, so
// that no parallel task has to edit go.mod. Not compiled into any binary.
package deps

import (
	_ "github.com/in-toto/attestation/go/predicates/vsa/v1"
	_ "github.com/in-toto/attestation/go/v1"
	_ "github.com/secure-systems-lab/go-securesystemslib/dsse"
	_ "google.golang.org/protobuf/encoding/protojson"
	_ "google.golang.org/protobuf/types/known/structpb"
	_ "google.golang.org/protobuf/types/known/timestamppb"
	_ "k8s.io/client-go/util/workqueue"
	_ "modernc.org/sqlite"
)
