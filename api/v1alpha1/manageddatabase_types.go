package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// State is the last known state of the external database.
// +kubebuilder:validation:Enum=Provisioning;Ready;Failed;Unknown;Deleting
type State string

const (
	StateProvisioning State = "Provisioning"
	StateReady        State = "Ready"
	StateFailed       State = "Failed"
	StateUnknown      State = "Unknown"
	StateDeleting     State = "Deleting"
)

// ManagedDatabaseSpec is the database a user orders.
type ManagedDatabaseSpec struct {
	// Engine is the database engine, for example postgres.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Engine string `json:"engine"`

	// SizeGB is the storage size in gigabytes.
	// +kubebuilder:validation:Minimum=1
	SizeGB int `json:"sizeGB"`
}

// ManagedDatabaseStatus is what the operator knows about the external database.
type ManagedDatabaseStatus struct {
	// State is the last known state of the database.
	State State `json:"state,omitempty"`

	// Message explains the state and says what a human has to do, if anything.
	Message string `json:"message,omitempty"`

	// Endpoint is the address to connect to, set only when the state is Ready.
	Endpoint string `json:"endpoint,omitempty"`

	// DatabaseID identifies the database in the provisioning API.
	DatabaseID string `json:"databaseID,omitempty"`

	// CreateAttemptedAt is set before a create request is sent. While it is set
	// without a databaseID, a database may exist and no other one is requested.
	CreateAttemptedAt *metav1.Time `json:"createAttemptedAt,omitempty"`
}

// ManagedDatabase is a database in the external provisioning API.
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Engine",type=string,JSONPath=`.spec.engine`
// +kubebuilder:printcolumn:name="Size",type=integer,JSONPath=`.spec.sizeGB`
// +kubebuilder:printcolumn:name="State",type=string,JSONPath=`.status.state`
// +kubebuilder:printcolumn:name="Endpoint",type=string,JSONPath=`.status.endpoint`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type ManagedDatabase struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec is immutable because the provisioning API cannot change a database; delete this resource (this destroys the data) and create a new one"
	Spec   ManagedDatabaseSpec   `json:"spec"`
	Status ManagedDatabaseStatus `json:"status,omitempty"`
}

// ManagedDatabaseList is a list of ManagedDatabase resources.
// +kubebuilder:object:root=true
type ManagedDatabaseList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []ManagedDatabase `json:"items"`
}
