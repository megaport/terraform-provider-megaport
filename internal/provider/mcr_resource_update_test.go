package provider

import (
	"context"
	"errors"
	"testing"

	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	megaport "github.com/megaport/megaportgo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mcrUpdateService records the modify request. Its error stops Update before
// the read and the prefix filter list calls.
type mcrUpdateService struct {
	megaport.MCRService

	modified []megaport.ModifyMCRRequest
}

func (s *mcrUpdateService) ModifyMCR(_ context.Context, req *megaport.ModifyMCRRequest) (*megaport.ModifyMCRResponse, error) {
	s.modified = append(s.modified, *req)
	return nil, errors.New("stop after modify")
}

func TestMCRUpdate_SendsCostCentre(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		planned *string
		want    string
	}{
		{name: "unchanged", planned: new("cc-1"), want: "cc-1"},
		{name: "changed", planned: new("cc-2"), want: "cc-2"},
		{name: "cleared", planned: new(""), want: ""},
		{name: "null keeps state", planned: nil, want: "cc-1"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()

			svc := &mcrUpdateService{}
			r := &mcrResource{client: &megaport.Client{MCRService: svc}}
			base, objType := mcrSchemaObjectType(t, ctx, r)

			stateAttrs := mcrPriorStateAttrs(objType)
			planAttrs := copyAttrs(stateAttrs)
			planAttrs["product_name"] = tftypes.NewValue(tftypes.String, "mcr-renamed")
			planAttrs["cost_centre"] = tftypes.NewValue(tftypes.String, tc.planned)

			req := fwresource.UpdateRequest{
				Plan:  tfsdk.Plan{Schema: base.Schema, Raw: tftypes.NewValue(objType, planAttrs)},
				State: tfsdk.State{Schema: base.Schema, Raw: tftypes.NewValue(objType, stateAttrs)},
			}
			resp := &fwresource.UpdateResponse{State: req.State}

			r.Update(ctx, req, resp)

			require.Len(t, resp.Diagnostics.Errors(), 1)
			assert.Equal(t, "Could not update MCR, unexpected error: stop after modify", resp.Diagnostics.Errors()[0].Detail())
			require.Len(t, svc.modified, 1)
			assert.Equal(t, "mcr-renamed", svc.modified[0].Name)
			assert.Equal(t, new(tc.want), svc.modified[0].CostCentre)
		})
	}
}
