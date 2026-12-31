package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// IdentityProviderSpec defines an OpenID Connect provider that authenticates
// the users of agents.
type IdentityProviderSpec struct {
	// Issuer is the URL of the provider, which its tokens carry as their iss
	// claim. The provider's metadata is read from
	// .well-known/openid-configuration below it.
	// +kubebuilder:validation:Pattern=`^https?://[^\s?#]+$`
	// +kubebuilder:validation:MaxLength=2048
	Issuer string `json:"issuer"`

	// JWKSURL is the URL of the provider's JSON Web Key Set. Defaults to the
	// jwks_uri of the provider's metadata.
	// +kubebuilder:validation:Pattern=`^https?://[^\s]+$`
	// +kubebuilder:validation:MaxLength=2048
	// +optional
	JWKSURL string `json:"jwksURL,omitempty"`

	// Claims names the claims of a token that describe its user, besides the
	// sub claim, which identifies the user.
	// +optional
	Claims *UserClaims `json:"claims,omitempty"`

	// TokenExchange lets agents act for their users: the platform exchanges the
	// token of a user for one that is limited to a tool server or to another
	// agent, as defined by RFC 8693.
	// +optional
	TokenExchange *TokenExchangeSpec `json:"tokenExchange,omitempty"`
}

// UserClaims names the claims that describe a user.
type UserClaims struct {
	// Username is the claim with a name of the user for display, such as
	// preferred_username or email. It is recorded with the runs of the user and
	// available to policies as run.user.name.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	// +optional
	Username string `json:"username,omitempty"`

	// Groups is the claim with the names of the user's groups, a string or a
	// list of strings. It is available to policies as run.user.groups and is not
	// recorded.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	// +optional
	Groups string `json:"groups,omitempty"`
}

// ClientAuthentication is the method with which the platform authenticates to
// the token endpoint of a provider.
// +kubebuilder:validation:Enum=ClientSecretBasic;ClientSecretPost
type ClientAuthentication string

const (
	// ClientAuthenticationBasic sends the client's ID and secret with HTTP Basic
	// authentication.
	ClientAuthenticationBasic ClientAuthentication = "ClientSecretBasic"

	// ClientAuthenticationPost sends the client's ID and secret in the body of
	// the request.
	ClientAuthenticationPost ClientAuthentication = "ClientSecretPost"
)

// TokenExchangeSpec configures the OAuth client that exchanges the tokens of
// users.
type TokenExchangeSpec struct {
	// TokenURL is the provider's token endpoint. Defaults to the
	// token_endpoint of the provider's metadata.
	// +kubebuilder:validation:Pattern=`^https?://[^\s]+$`
	// +kubebuilder:validation:MaxLength=2048
	// +optional
	TokenURL string `json:"tokenURL,omitempty"`

	// ClientID identifies the OAuth client. What the provider permits this
	// client to request bounds what agents can do for their users.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	ClientID string `json:"clientID"`

	// ClientSecretRef references the Secret key that holds the client's secret.
	// The secret is never exposed to agents.
	ClientSecretRef SecretKeyReference `json:"clientSecretRef"`

	// ClientAuthentication is the method with which the client authenticates.
	// +kubebuilder:default=ClientSecretBasic
	// +optional
	ClientAuthentication ClientAuthentication `json:"clientAuthentication,omitempty"`
}

// ClientSecretRef returns the reference to the secret of the client that
// exchanges tokens, or nil if the provider does not exchange tokens.
func (s *IdentityProviderSpec) ClientSecretRef() *SecretKeyReference {
	if s.TokenExchange == nil {
		return nil
	}
	return &s.TokenExchange.ClientSecretRef
}

// IdentityProviderStatus defines the observed state of an IdentityProvider.
type IdentityProviderStatus struct {
	// ObservedGeneration is the most recent generation observed by the controller.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions represent the latest observations of the provider's state.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:categories=kap
// +kubebuilder:printcolumn:name="Issuer",type=string,JSONPath=`.spec.issuer`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// IdentityProvider is an OpenID Connect provider whose users agents serve, and
// which issues the tokens with which agents act for them.
type IdentityProvider struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   IdentityProviderSpec   `json:"spec"`
	Status IdentityProviderStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// IdentityProviderList contains a list of IdentityProvider.
type IdentityProviderList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []IdentityProvider `json:"items"`
}

func init() {
	registerTypes(&IdentityProvider{}, &IdentityProviderList{})
}
