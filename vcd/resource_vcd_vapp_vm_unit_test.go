//go:build unit || ALL

package vcd

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
)

// Test_powerOnAfterFailedUpdate checks when a VM that an update powered off is powered on again after the
// update failed, and that the diagnostics of the update are kept
func Test_powerOnAfterFailedUpdate(t *testing.T) {
	updateErr := diag.Errorf("error changing VM spec section: invalid hardware version")
	tests := []struct {
		name             string
		powerOnRequested bool
		status           string
		statusErr        error
		powerOnErr       error

		wantPowerOn bool
		want        diag.Diagnostics
	}{
		{
			name:             "powered off VM is powered on",
			powerOnRequested: true,
			status:           "POWERED_OFF",
			wantPowerOn:      true,
			want:             updateErr,
		},
		{
			name:             "power_on false leaves the VM off",
			powerOnRequested: false,
			status:           "POWERED_OFF",
			want:             updateErr,
		},
		{
			name:             "running VM is left alone",
			powerOnRequested: true,
			status:           "POWERED_ON",
			want:             updateErr,
		},
		{
			name:             "failed power on adds an error",
			powerOnRequested: true,
			status:           "POWERED_OFF",
			powerOnErr:       fmt.Errorf("HTTP 503"),
			wantPowerOn:      true,
			want: append(diag.Diagnostics{}, append(updateErr,
				diag.Errorf("VM test-vm was powered off for this update and could not be powered on again: HTTP 503")...)...),
		},
		{
			name:             "failed status check adds an error",
			powerOnRequested: true,
			statusErr:        fmt.Errorf("HTTP 503"),
			want: append(diag.Diagnostics{}, append(updateErr,
				diag.Errorf("VM test-vm was powered off for this update and could not be powered on again: HTTP 503")...)...),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			poweredOn := false
			getStatus := func() (string, error) {
				return tt.status, tt.statusErr
			}
			powerOn := func() error {
				poweredOn = true
				return tt.powerOnErr
			}

			got := powerOnAfterFailedUpdate("test-vm", tt.powerOnRequested, getStatus, powerOn, append(diag.Diagnostics{}, updateErr...))

			if poweredOn != tt.wantPowerOn {
				t.Errorf("powered on = %v, want %v", poweredOn, tt.wantPowerOn)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("diagnostics = %v, want %v", got, tt.want)
			}
		})
	}
}
