package server

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	recordsv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1beta1"
)

const recordsGroupPath = "/apis/records.kap.dev"

// recordsVersions are the versions in which the records API is served, the preferred one
// first. Their types are the same, so objects only differ in their apiVersion.
var recordsVersions = []string{recordsv1beta1.GroupVersion.Version, "v1alpha1"}

// recordsVersion returns the version of the records API that a request uses.
func recordsVersion(r *http.Request) string {
	version, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, recordsGroupPath+"/"), "/")
	return version
}

// handleRecords registers the handler of a path of the records API, such as
// "/namespaces/{namespace}/runs", in all versions.
func handleRecords(mux *http.ServeMux, method, path string, h http.HandlerFunc) {
	for _, version := range recordsVersions {
		handler := h
		// Discovery is not worth a warning: clients read all versions of an API.
		if version != recordsVersions[0] && path != "" {
			handler = deprecated(version, h)
		}
		mux.HandleFunc(method+" "+recordsGroupPath+"/"+version+path, handler)
	}
}

// deprecated adds the warning to responses that clients of the Kubernetes API show to
// their users.
func deprecated(version string, h http.HandlerFunc) http.HandlerFunc {
	group := recordsv1beta1.GroupVersion.Group
	warning := fmt.Sprintf(`299 - "%[1]s/%[2]s is deprecated; use %[1]s/%[3]s"`, group, version, recordsVersions[0])
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Warning", warning)
		h(w, r)
	}
}

// writeRecord writes an object of the records API, or a list of them, in the version of
// the request.
func writeRecord(w http.ResponseWriter, r *http.Request, status int, obj any) {
	if version := recordsVersion(r); version != recordsVersions[0] {
		obj = inRecordsVersion(reflect.ValueOf(obj), version).Interface()
	}
	writeJSON(w, status, obj)
}

// inRecordsVersion returns a copy of an object and its items in another version. The
// original may be shared with other requests.
func inRecordsVersion(obj reflect.Value, version string) reflect.Value {
	obj = reflect.Indirect(obj)
	out := reflect.New(obj.Type()).Elem()
	out.Set(obj)
	if f := out.FieldByName("TypeMeta"); f.IsValid() {
		t := f.Addr().Interface().(*metav1.TypeMeta)
		t.APIVersion = recordsv1beta1.GroupVersion.Group + "/" + version
	}
	if items := out.FieldByName("Items"); items.IsValid() && !items.IsNil() {
		copies := reflect.MakeSlice(items.Type(), items.Len(), items.Len())
		for i := range items.Len() {
			copies.Index(i).Set(inRecordsVersion(items.Index(i), version))
		}
		items.Set(copies)
	}
	return out
}
