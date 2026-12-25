//go:build unit || ALL

package vcd

import (
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
	"github.com/vmware/go-vcloud-director/v2/types/v56"
)

// Test_setGuestProperties checks what is stored in state for each combination of the previous value
// and the properties returned by VCD
func Test_setGuestProperties(t *testing.T) {
	noProperties := &types.ProductSectionList{ProductSection: &types.ProductSection{}}
	oneProperty := &types.ProductSectionList{ProductSection: &types.ProductSection{
		Property: []*types.Property{{Key: "new", Value: &types.Value{Value: "new-value"}}},
	}}
	storedProperty := map[string]string{"guest_properties.%": "1", "guest_properties.old": "old-value"}
	emptyMap := map[string]string{"guest_properties.%": "0"}
	notSet := map[string]string{}

	tests := []struct {
		name       string
		state      map[string]string
		properties *types.ProductSectionList
		want       map[string]string
	}{
		{name: "stored-nil-list", state: storedProperty, properties: nil, want: emptyMap},
		{name: "stored-nil-section", state: storedProperty, properties: &types.ProductSectionList{}, want: emptyMap},
		{name: "stored-no-properties", state: storedProperty, properties: noProperties, want: emptyMap},
		{name: "stored-one-property", state: storedProperty, properties: oneProperty,
			want: map[string]string{"guest_properties.%": "1", "guest_properties.new": "new-value"}},
		{name: "empty-no-properties", state: emptyMap, properties: noProperties, want: emptyMap},
		{name: "null-no-properties", state: notSet, properties: noProperties, want: notSet},
		{name: "null-one-property", state: notSet, properties: oneProperty,
			want: map[string]string{"guest_properties.%": "1", "guest_properties.new": "new-value"}},
	}

	resources := map[string]*schema.Resource{
		"vcd_vapp":    resourceVcdVApp(),
		"vcd_vapp_vm": resourceVcdVAppVm(),
		"vcd_vm":      resourceVcdStandaloneVm(),
	}
	for resourceName, res := range resources {
		for _, tt := range tests {
			t.Run(resourceName+"/"+tt.name, func(t *testing.T) {
				d := res.Data(&terraform.InstanceState{ID: "test-id", Attributes: tt.state})
				if err := setGuestProperties(d, tt.properties); err != nil {
					t.Fatalf("setGuestProperties() error = %s", err)
				}
				if got := guestPropertiesInState(d); !reflect.DeepEqual(got, tt.want) {
					t.Errorf("guest properties in state = %v, want %v", got, tt.want)
				}
			})
		}

		// During creation the previous value comes from the configuration and not from the state
		t.Run(resourceName+"/planned-no-properties", func(t *testing.T) {
			d := schema.TestResourceDataRaw(t, res.Schema, map[string]interface{}{
				"guest_properties": map[string]interface{}{"old": "old-value"},
			})
			d.SetId("test-id")
			if err := setGuestProperties(d, noProperties); err != nil {
				t.Fatalf("setGuestProperties() error = %s", err)
			}
			if got := guestPropertiesInState(d); !reflect.DeepEqual(got, emptyMap) {
				t.Errorf("guest properties in state = %v, want %v", got, emptyMap)
			}
		})
	}
}

// guestPropertiesInState returns only the state attributes that belong to `guest_properties`
func guestPropertiesInState(d *schema.ResourceData) map[string]string {
	result := make(map[string]string)
	for key, value := range d.State().Attributes {
		if strings.HasPrefix(key, "guest_properties.") {
			result[key] = value
		}
	}
	return result
}
