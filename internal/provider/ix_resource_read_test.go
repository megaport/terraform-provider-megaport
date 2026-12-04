package provider

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"

	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	megaport "github.com/megaport/megaportgo"
)

const ixReadTestUID = "ix-uid-123"

// ErrorResponse.Error() dereferences Response.Request, so both have to be set.
func ixAPIError(statusCode int, message string) *megaport.ErrorResponse {
	return &megaport.ErrorResponse{
		Response: &http.Response{
			StatusCode: statusCode,
			Request: &http.Request{
				Method: http.MethodGet,
				URL:    &url.URL{Scheme: "https", Host: "api.megaport.com", Path: "/v2/product/" + ixReadTestUID},
			},
		},
		Message: message,
	}
}

// ixTestProducts lists ixReadTestUID under the second of two ports, so a lookup
// that takes the first product fails.
func ixTestProducts() *MockProductService {
	return &MockProductService{ListProductsResult: []megaport.Product{
		&megaport.Port{UID: "other-port-uid", AssociatedIXs: []*megaport.IX{{ProductUID: "other-ix-uid"}}},
		&megaport.Port{UID: ixTestPortUID, AssociatedIXs: []*megaport.IX{{ProductUID: "other-ix-uid"}, {ProductUID: ixReadTestUID}}},
	}}
}

// runIXRead drives ixResource.Read against a stubbed GetIX, and returns the
// response alongside the state it started from so callers can assert the state
// was either cleared or left exactly as it was. The state starts as an import
// leaves it, with requested_product_uid null.
func runIXRead(t *testing.T, ix *megaport.IX, getIXErr error) (*fwresource.ReadResponse, tftypes.Value) {
	t.Helper()
	return runIXReadWith(t, ix, getIXErr, ixTestProducts(), "")
}

// runIXReadWith is runIXRead with the product list and the state's requested_product_uid (empty for null).
func runIXReadWith(t *testing.T, ix *megaport.IX, getIXErr error, products *MockProductService, requestedUID string) (*fwresource.ReadResponse, tftypes.Value) {
	t.Helper()
	ctx := context.Background()

	r := &ixResource{client: &megaport.Client{
		IXService:      &MockIXService{GetIXResult: ix, GetIXErr: getIXErr},
		ProductService: products,
	}}

	schemaResp := fwresource.SchemaResponse{}
	r.Schema(ctx, fwresource.SchemaRequest{}, &schemaResp)
	s := schemaResp.Schema

	schemaObjType, ok := s.Type().TerraformType(ctx).(tftypes.Object)
	require.True(t, ok, "schema type is not tftypes.Object")

	stateAttrs := nullValueMap(schemaObjType)
	stateAttrs["product_uid"] = tftypes.NewValue(tftypes.String, ixReadTestUID)
	stateAttrs["product_name"] = tftypes.NewValue(tftypes.String, "test-ix")
	if requestedUID != "" {
		stateAttrs["requested_product_uid"] = tftypes.NewValue(tftypes.String, requestedUID)
	}
	stateVal := tftypes.NewValue(schemaObjType, stateAttrs)

	state := tfsdk.State{Schema: s, Raw: stateVal}
	resp := &fwresource.ReadResponse{State: state}
	r.Read(ctx, fwresource.ReadRequest{State: state}, resp)

	return resp, stateVal
}

// TestIXReadClearsStateOnNotFound covers the IX being deleted outside
// Terraform, in both forms the API reports it.
func TestIXReadClearsStateOnNotFound(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
	}{
		{"404", ixAPIError(http.StatusNotFound, "Not Found")},
		{"400_could_not_find_service", ixAPIError(http.StatusBadRequest, "Could not find a service with UID "+ixReadTestUID)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp, _ := runIXRead(t, nil, tc.err)

			assert.False(t, resp.Diagnostics.HasError(), "expected no diagnostic, got: %v", resp.Diagnostics.Errors())
			assert.True(t, resp.State.Raw.IsNull(), "expected the IX to be removed from state")
		})
	}
}

// TestIXReadKeepsStateOnOtherErrors covers the reason this branch exists: a
// transient failure must not drop a live, billing IX out of state.
func TestIXReadKeepsStateOnOtherErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
	}{
		{"500", ixAPIError(http.StatusInternalServerError, "Internal Server Error")},
		{"401_expired_token", ixAPIError(http.StatusUnauthorized, "Token has expired")},
		{"400_unrelated_message", ixAPIError(http.StatusBadRequest, "Invalid request")},
		{"transport_failure", errors.New("dial tcp: lookup api.megaport.com: no such host")},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp, stateVal := runIXRead(t, nil, tc.err)

			require.True(t, resp.Diagnostics.HasError(), "expected a diagnostic")
			require.Len(t, resp.Diagnostics.Errors(), 1)
			assert.Equal(t, "Error Reading IX", resp.Diagnostics.Errors()[0].Summary())
			assert.Contains(t, resp.Diagnostics.Errors()[0].Detail(), ixReadTestUID)
			assert.Contains(t, resp.Diagnostics.Errors()[0].Detail(), tc.err.Error())
			assert.True(t, resp.State.Raw.Equal(stateVal), "expected state to be left untouched")
		})
	}
}

// TestIXReadClearsStateOnDecommissioned covers the other way the API reports a
// gone IX: a 200 carrying a terminal provisioning status. CANCELLED is not
// terminal, the IX stays live until the end of its term, so clearing state on
// it would propose a duplicate against a service that is still billing.
func TestIXReadClearsStateOnDecommissioned(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		status     string
		wantAbsent bool
	}{
		{"decommissioned", megaport.STATUS_DECOMMISSIONED, true},
		{"cancelled", megaport.STATUS_CANCELLED, false},
		{"live", megaport.SERVICE_LIVE, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ix := &megaport.IX{ProductUID: ixReadTestUID, ProductName: "test-ix", ProvisioningStatus: tc.status}
			resp, _ := runIXRead(t, ix, nil)

			assert.False(t, resp.Diagnostics.HasError(), "expected no diagnostic, got: %v", resp.Diagnostics.Errors())
			assert.Equal(t, tc.wantAbsent, resp.State.Raw.IsNull(), "unexpected state presence for status %q", tc.status)
		})
	}
}

// An import leaves requested_product_uid null, so Read takes it from the
// product that lists the IX.
func TestIXReadFillsRequestedProductUIDAfterImport(t *testing.T) {
	t.Parallel()
	ix := &megaport.IX{ProductUID: ixReadTestUID, ProductName: "test-ix", ProvisioningStatus: megaport.SERVICE_LIVE}

	resp, _ := runIXRead(t, ix, nil)

	require.False(t, resp.Diagnostics.HasError(), "expected no diagnostic, got: %v", resp.Diagnostics.Errors())
	var got ixResourceModel
	require.False(t, resp.State.Get(context.Background(), &got).HasError())
	assert.Equal(t, ixTestPortUID, got.RequestedProductUID.ValueString())
}

// A refresh of an IX that already holds the UID must not list every product.
func TestIXReadKeepsRequestedProductUID(t *testing.T) {
	t.Parallel()
	ix := &megaport.IX{ProductUID: ixReadTestUID, ProductName: "test-ix", ProvisioningStatus: megaport.SERVICE_LIVE}
	products := ixTestProducts()

	resp, _ := runIXReadWith(t, ix, nil, products, "state-port-uid")

	require.False(t, resp.Diagnostics.HasError(), "expected no diagnostic, got: %v", resp.Diagnostics.Errors())
	var got ixResourceModel
	require.False(t, resp.State.Get(context.Background(), &got).HasError())
	assert.Equal(t, "state-port-uid", got.RequestedProductUID.ValueString())
	assert.Zero(t, products.ListProductsCalls)
}

// Read must not guess the product when the list fails or omits the IX.
func TestIXReadErrorsWhenTheAPIReturnsNoProductUID(t *testing.T) {
	t.Parallel()
	ix := &megaport.IX{ProductName: "test-ix", ProvisioningStatus: megaport.SERVICE_LIVE}

	resp, stateVal := runIXRead(t, ix, nil)

	require.Len(t, resp.Diagnostics.Errors(), 1)
	assert.Equal(t, "Error Reading IX", resp.Diagnostics.Errors()[0].Summary())
	assert.Contains(t, resp.Diagnostics.Errors()[0].Detail(), "no product_uid")
	assert.True(t, resp.State.Raw.Equal(stateVal), "expected state to be left untouched")
}

func TestIXReadErrorsWhenItCannotFindTheProduct(t *testing.T) {
	t.Parallel()
	ix := &megaport.IX{ProductUID: ixReadTestUID, ProductName: "test-ix", ProvisioningStatus: megaport.SERVICE_LIVE}

	tests := []struct {
		name       string
		products   *MockProductService
		wantDetail string
	}{
		{"list fails", &MockProductService{ListProductsErr: errors.New("products unavailable")}, "products unavailable"},
		{"no product lists the IX", &MockProductService{ListProductsResult: []megaport.Product{
			&megaport.Port{UID: ixTestPortUID, AssociatedIXs: []*megaport.IX{{ProductUID: "other-ix-uid"}}},
		}}, "no product lists the IX"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp, stateVal := runIXReadWith(t, ix, nil, tc.products, "")

			require.True(t, resp.Diagnostics.HasError(), "expected a diagnostic")
			require.Len(t, resp.Diagnostics.Errors(), 1)
			assert.Equal(t, "Error Reading IX", resp.Diagnostics.Errors()[0].Summary())
			assert.Contains(t, resp.Diagnostics.Errors()[0].Detail(), ixReadTestUID)
			assert.Contains(t, resp.Diagnostics.Errors()[0].Detail(), tc.wantDetail)
			assert.True(t, resp.State.Raw.Equal(stateVal), "expected state to be left untouched")
		})
	}
}
