//go:build unit || ALL

package vcd

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

// Test_vmStateAfterFailedCreate checks what is stored in state and which diagnostics are returned when the creation of a
// VM fails
func Test_vmStateAfterFailedCreate(t *testing.T) {
	const vmId = "urn:vcloud:vm:11111111-1111-1111-1111-111111111111"

	// 'firmware' is 'bios' in the configuration and 'efi' in the created VM
	readActualVm := func(d *schema.ResourceData) diag.Diagnostics {
		dSet(d, "firmware", "efi")
		return nil
	}

	tests := []struct {
		name         string
		id           string
		readVm       func(d *schema.ResourceData) diag.Diagnostics
		wantRead     bool
		wantFirmware string
		wantWarning  string // Part of the only expected warning. No warnings are expected if empty
	}{
		{
			name:         "vm-not-created",
			id:           "",
			readVm:       readActualVm,
			wantRead:     false,
			wantFirmware: "bios",
		},
		{
			name:         "read-succeeds",
			id:           vmId,
			readVm:       readActualVm,
			wantRead:     true,
			wantFirmware: "efi",
		},
		{
			name: "read-returns-warning",
			id:   vmId,
			readVm: func(d *schema.ResourceData) diag.Diagnostics {
				return append(readActualVm(d), diag.Diagnostic{Severity: diag.Warning, Summary: "read warning"})
			},
			wantRead:     true,
			wantFirmware: "efi",
			wantWarning:  "read warning",
		},
		{
			name: "read-fails",
			id:   vmId,
			readVm: func(d *schema.ResourceData) diag.Diagnostics {
				return diag.Errorf("read error")
			},
			wantRead:     true,
			wantFirmware: "bios",
			wantWarning:  "read error",
		},
		{
			name: "read-removes-id",
			id:   vmId,
			readVm: func(d *schema.ResourceData) diag.Diagnostics {
				d.SetId("")
				return nil
			},
			wantRead:     true,
			wantFirmware: "bios",
			wantWarning:  "was not found",
		},
	}

	resources := map[string]*schema.Resource{
		"vcd_vapp_vm": resourceVcdVAppVm(),
		"vcd_vm":      resourceVcdStandaloneVm(),
	}
	for resourceName, res := range resources {
		for _, tt := range tests {
			t.Run(resourceName+"/"+tt.name, func(t *testing.T) {
				d := schema.TestResourceDataRaw(t, res.Schema, map[string]interface{}{
					"name":     "test-vm",
					"firmware": "bios",
				})
				d.SetId(tt.id)

				readCalled := false
				diags := vmStateAfterFailedCreate(d, nil, diag.Errorf("create error"),
					func(d *schema.ResourceData, _ interface{}, origin string) diag.Diagnostics {
						readCalled = true
						// With 'resource' origin the read function removes the ID when the VM is not found
						if origin != "create" {
							t.Errorf("read origin = '%s', want 'create'", origin)
						}
						return tt.readVm(d)
					})

				if readCalled != tt.wantRead {
					t.Errorf("VM read called = %t, want %t", readCalled, tt.wantRead)
				}
				if d.Id() != tt.id {
					t.Errorf("ID = '%s', want '%s'", d.Id(), tt.id)
				}
				if got := d.Get("firmware").(string); got != tt.wantFirmware {
					t.Errorf("firmware = '%s', want '%s'", got, tt.wantFirmware)
				}

				var createErrors, warnings []string
				for _, item := range diags {
					if item.Severity == diag.Error {
						createErrors = append(createErrors, item.Summary)
					} else {
						warnings = append(warnings, item.Summary+" "+item.Detail)
					}
				}
				if len(createErrors) != 1 || createErrors[0] != "create error" {
					t.Errorf("errors = %v, want only the original create error", createErrors)
				}
				if tt.wantWarning == "" && len(warnings) != 0 {
					t.Errorf("unexpected warnings: %v", warnings)
				}
				if tt.wantWarning != "" && (len(warnings) != 1 || !strings.Contains(warnings[0], tt.wantWarning)) {
					t.Errorf("warnings = %v, want one that contains '%s'", warnings, tt.wantWarning)
				}
			})
		}
	}
}

// Test_resourceVcdVAppVmDelete_emptyVappName checks that an error is returned instead of a panic when the VM has no
// `vapp_name` in state and cannot be read
func Test_resourceVcdVAppVmDelete_emptyVappName(t *testing.T) {
	d := schema.TestResourceDataRaw(t, resourceVcdStandaloneVm().Schema, map[string]interface{}{"name": "test-vm"})
	d.SetId("urn:vcloud:vm:11111111-1111-1111-1111-111111111111")

	// The client has no Org configured, therefore the read fails before any API call
	diags := resourceVcdVAppVmDelete(context.Background(), d, &VCDClient{})
	if !diags.HasError() {
		t.Fatal("expected an error, got none")
	}
	if d.Id() == "" {
		t.Error("the ID must be kept when the VM was not deleted")
	}
}
