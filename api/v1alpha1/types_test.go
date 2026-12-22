package v1alpha1_test

import (
	"os"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"

	"managed-database-operator/api/v1alpha1"
)

func TestSampleDecodesStrictly(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile("../../config/samples/orders.yaml")
	if err != nil {
		t.Fatal(err)
	}
	decoder := serializer.NewCodecFactory(scheme, serializer.EnableStrict).UniversalDeserializer()

	obj, _, err := decoder.Decode(manifest, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	db, ok := obj.(*v1alpha1.ManagedDatabase)
	if !ok {
		t.Fatalf("decoded %T", obj)
	}
	want := v1alpha1.ManagedDatabaseSpec{Engine: "postgres", SizeGB: 20}
	if db.Name != "orders" || db.Spec != want {
		t.Fatalf("got name %q spec %+v", db.Name, db.Spec)
	}
}
