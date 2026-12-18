//go:build unit || ALL

package vcd

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
)

// Test_previousDhcpNicIps checks that the IPs of DHCP NICs are only taken from the prior state when the
// NIC still has the same MAC address, network and IP allocation mode.
func Test_previousDhcpNicIps(t *testing.T) {
	nic := func(mac, name, mode, ip string) map[string]interface{} {
		return map[string]interface{}{
			"mac":                mac,
			"name":               name,
			"ip_allocation_mode": mode,
			"ip":                 ip,
		}
	}
	currentNics := []map[string]interface{}{
		nic("00:50:56:00:00:01", "net-a", "DHCP", ""),
		nic("00:50:56:00:00:02", "net-b", "POOL", "10.0.1.10"),
		nic("00:50:56:00:00:03", "net-c", "DHCP", ""),
	}

	tests := []struct {
		name           string
		previousNics   []interface{}
		currentNics    []map[string]interface{}
		dhcpNicIndexes []int
		want           map[int]string
	}{
		{
			name: "same NICs",
			previousNics: []interface{}{
				nic("00:50:56:00:00:01", "net-a", "DHCP", "10.0.0.10"),
				nic("00:50:56:00:00:02", "net-b", "POOL", "10.0.1.10"),
				nic("00:50:56:00:00:03", "net-c", "DHCP", "10.0.2.10"),
			},
			currentNics:    currentNics,
			dhcpNicIndexes: []int{0, 2},
			want:           map[int]string{0: "10.0.0.10", 2: "10.0.2.10"},
		},
		{
			name:           "no prior state",
			previousNics:   nil,
			currentNics:    currentNics,
			dhcpNicIndexes: []int{0, 2},
			want:           map[int]string{},
		},
		{
			name: "no IP in prior state",
			previousNics: []interface{}{
				nic("00:50:56:00:00:01", "net-a", "DHCP", ""),
				nic("00:50:56:00:00:02", "net-b", "POOL", "10.0.1.10"),
				nic("00:50:56:00:00:03", "net-c", "DHCP", "10.0.2.10"),
			},
			currentNics:    currentNics,
			dhcpNicIndexes: []int{0, 2},
			want:           map[int]string{2: "10.0.2.10"},
		},
		{
			name: "MAC address changed",
			previousNics: []interface{}{
				nic("00:50:56:00:00:99", "net-a", "DHCP", "10.0.0.10"),
				nic("00:50:56:00:00:02", "net-b", "POOL", "10.0.1.10"),
				nic("00:50:56:00:00:03", "net-c", "DHCP", "10.0.2.10"),
			},
			currentNics:    currentNics,
			dhcpNicIndexes: []int{0, 2},
			want:           map[int]string{2: "10.0.2.10"},
		},
		{
			name: "network changed",
			previousNics: []interface{}{
				nic("00:50:56:00:00:01", "net-old", "DHCP", "10.0.0.10"),
				nic("00:50:56:00:00:02", "net-b", "POOL", "10.0.1.10"),
				nic("00:50:56:00:00:03", "net-c", "DHCP", "10.0.2.10"),
			},
			currentNics:    currentNics,
			dhcpNicIndexes: []int{0, 2},
			want:           map[int]string{2: "10.0.2.10"},
		},
		{
			name: "IP allocation mode changed to DHCP",
			previousNics: []interface{}{
				nic("00:50:56:00:00:01", "net-a", "POOL", "10.0.0.10"),
				nic("00:50:56:00:00:02", "net-b", "POOL", "10.0.1.10"),
				nic("00:50:56:00:00:03", "net-c", "DHCP", "10.0.2.10"),
			},
			currentNics:    currentNics,
			dhcpNicIndexes: []int{0, 2},
			want:           map[int]string{2: "10.0.2.10"},
		},
		{
			name: "NIC added",
			previousNics: []interface{}{
				nic("00:50:56:00:00:01", "net-a", "DHCP", "10.0.0.10"),
				nic("00:50:56:00:00:02", "net-b", "POOL", "10.0.1.10"),
			},
			currentNics:    currentNics,
			dhcpNicIndexes: []int{0, 2},
			want:           map[int]string{0: "10.0.0.10"},
		},
		{
			name: "NIC removed",
			previousNics: []interface{}{
				nic("00:50:56:00:00:01", "net-a", "DHCP", "10.0.0.10"),
				nic("00:50:56:00:00:02", "net-b", "POOL", "10.0.1.10"),
				nic("00:50:56:00:00:03", "net-c", "DHCP", "10.0.2.10"),
			},
			currentNics:    currentNics[:1],
			dhcpNicIndexes: []int{0, 2},
			want:           map[int]string{0: "10.0.0.10"},
		},
		{
			name: "NIC without network",
			previousNics: []interface{}{
				nic("00:50:56:00:00:01", "", "DHCP", "10.0.0.10"),
			},
			currentNics: []map[string]interface{}{
				// readNetworks does not set "name" for a NIC that is not connected to a network
				{"mac": "00:50:56:00:00:01", "ip_allocation_mode": "DHCP"},
			},
			dhcpNicIndexes: []int{0},
			want:           map[int]string{0: "10.0.0.10"},
		},
		{
			name: "invalid NIC index",
			previousNics: []interface{}{
				nic("00:50:56:00:00:01", "net-a", "DHCP", "10.0.0.10"),
			},
			currentNics:    currentNics,
			dhcpNicIndexes: []int{-1, 5},
			want:           map[int]string{},
		},
		{
			name:           "unexpected prior state element",
			previousNics:   []interface{}{"not a map"},
			currentNics:    currentNics,
			dhcpNicIndexes: []int{0},
			want:           map[int]string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := previousDhcpNicIps(tt.previousNics, tt.currentNics, tt.dhcpNicIndexes)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("previousDhcpNicIps() = %v, want %v", got, tt.want)
			}
		})
	}
}

// Test_allDhcpNicIpsKnown checks that the short DHCP wait is only used when every DHCP NIC has a known IP.
func Test_allDhcpNicIpsKnown(t *testing.T) {
	tests := []struct {
		name           string
		dhcpNicIndexes []int
		knownIps       map[int]string
		want           bool
	}{
		{
			name:           "all known",
			dhcpNicIndexes: []int{0, 2},
			knownIps:       map[int]string{0: "10.0.0.10", 2: "10.0.2.10"},
			want:           true,
		},
		{
			name:           "one missing",
			dhcpNicIndexes: []int{0, 2},
			knownIps:       map[int]string{0: "10.0.0.10"},
			want:           false,
		},
		{
			name:           "one empty",
			dhcpNicIndexes: []int{0, 2},
			knownIps:       map[int]string{0: "10.0.0.10", 2: ""},
			want:           false,
		},
		{
			name:           "none known",
			dhcpNicIndexes: []int{0},
			knownIps:       map[int]string{},
			want:           false,
		},
		{
			name:           "no DHCP NICs",
			dhcpNicIndexes: nil,
			knownIps:       map[int]string{},
			want:           true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := allDhcpNicIpsKnown(tt.dhcpNicIndexes, tt.knownIps); got != tt.want {
				t.Errorf("allDhcpNicIpsKnown() = %v, want %v", got, tt.want)
			}
		})
	}
}

// Test_setDhcpNicIps checks how long a VM read waits for DHCP IPs and which IP each DHCP NIC gets
func Test_setDhcpNicIps(t *testing.T) {
	// NIC 0 and 2 use DHCP, NIC 1 uses a pool IP
	currentNics := func() []map[string]interface{} {
		return []map[string]interface{}{
			{"mac": "00:50:56:00:00:01", "name": "net-a", "ip_allocation_mode": "DHCP", "ip": ""},
			{"mac": "00:50:56:00:00:02", "name": "net-b", "ip_allocation_mode": "POOL", "ip": "10.0.1.10"},
			{"mac": "00:50:56:00:00:03", "name": "net-c", "ip_allocation_mode": "DHCP", "ip": ""},
		}
	}
	previousNics := func(ip0, ip2 string) []interface{} {
		return []interface{}{
			map[string]interface{}{"mac": "00:50:56:00:00:01", "name": "net-a", "ip_allocation_mode": "DHCP", "ip": ip0},
			map[string]interface{}{"mac": "00:50:56:00:00:02", "name": "net-b", "ip_allocation_mode": "POOL", "ip": "10.0.1.10"},
			map[string]interface{}{"mac": "00:50:56:00:00:03", "name": "net-c", "ip_allocation_mode": "DHCP", "ip": ip2},
		}
	}
	changedMac := previousNics("10.0.0.10", "10.0.2.10")
	changedMac[2].(map[string]interface{})["mac"] = "00:50:56:00:00:99"

	tests := []struct {
		name           string
		previousNics   []interface{}
		reuse          bool
		maxWaitSeconds int
		reportedIps    []string
		reportTimeout  bool
		reportErr      error

		wantWaitSeconds int
		wantIps         []string
		wantTimedOut    bool
		wantErr         bool
	}{
		{
			name:            "refresh with known IPs waits briefly",
			previousNics:    previousNics("10.0.0.10", "10.0.2.10"),
			reuse:           true,
			maxWaitSeconds:  600,
			reportedIps:     []string{"10.0.0.10", "10.0.2.10"},
			wantWaitSeconds: dhcpRefreshQuickCheckSeconds,
			wantIps:         []string{"10.0.0.10", "10.0.1.10", "10.0.2.10"},
		},
		{
			name:            "refresh does not increase a shorter configured wait",
			previousNics:    previousNics("10.0.0.10", "10.0.2.10"),
			reuse:           true,
			maxWaitSeconds:  10,
			reportedIps:     []string{"10.0.0.10", "10.0.2.10"},
			wantWaitSeconds: 10,
			wantIps:         []string{"10.0.0.10", "10.0.1.10", "10.0.2.10"},
		},
		{
			name:            "refresh keeps known IPs when nothing is reported",
			previousNics:    previousNics("10.0.0.10", "10.0.2.10"),
			reuse:           true,
			maxWaitSeconds:  600,
			reportedIps:     []string{"", ""},
			reportTimeout:   true,
			wantWaitSeconds: dhcpRefreshQuickCheckSeconds,
			wantIps:         []string{"10.0.0.10", "10.0.1.10", "10.0.2.10"},
		},
		{
			name:            "refresh uses newly reported IPs",
			previousNics:    previousNics("10.0.0.10", "10.0.2.10"),
			reuse:           true,
			maxWaitSeconds:  600,
			reportedIps:     []string{"10.0.0.20", ""},
			reportTimeout:   true,
			wantWaitSeconds: dhcpRefreshQuickCheckSeconds,
			wantIps:         []string{"10.0.0.20", "10.0.1.10", "10.0.2.10"},
		},
		{
			name:            "refresh with partially known IPs waits the full time",
			previousNics:    previousNics("10.0.0.10", ""),
			reuse:           true,
			maxWaitSeconds:  600,
			reportedIps:     []string{"", ""},
			reportTimeout:   true,
			wantWaitSeconds: 600,
			wantIps:         []string{"10.0.0.10", "10.0.1.10", ""},
			wantTimedOut:    true,
		},
		{
			name:            "refresh of a changed NIC waits the full time and does not reuse its IP",
			previousNics:    changedMac,
			reuse:           true,
			maxWaitSeconds:  600,
			reportedIps:     []string{"", ""},
			reportTimeout:   true,
			wantWaitSeconds: 600,
			wantIps:         []string{"10.0.0.10", "10.0.1.10", ""},
			wantTimedOut:    true,
		},
		{
			name:            "update waits the full time and does not reuse known IPs",
			previousNics:    previousNics("10.0.0.10", "10.0.2.10"),
			reuse:           false,
			maxWaitSeconds:  600,
			reportedIps:     []string{"", "10.0.2.20"},
			reportTimeout:   true,
			wantWaitSeconds: 600,
			wantIps:         []string{"", "10.0.1.10", "10.0.2.20"},
			wantTimedOut:    true,
		},
		{
			name:            "create waits the full time",
			previousNics:    nil,
			reuse:           false,
			maxWaitSeconds:  600,
			reportedIps:     []string{"10.0.0.10", "10.0.2.10"},
			wantWaitSeconds: 600,
			wantIps:         []string{"10.0.0.10", "10.0.1.10", "10.0.2.10"},
		},
		{
			name:            "timeout of a configured wait shorter than the quick check is reported",
			previousNics:    previousNics("10.0.0.10", "10.0.2.10"),
			reuse:           true,
			maxWaitSeconds:  10,
			reportedIps:     []string{"", ""},
			reportTimeout:   true,
			wantWaitSeconds: 10,
			wantIps:         []string{"10.0.0.10", "10.0.1.10", "10.0.2.10"},
			wantTimedOut:    true,
		},
		{
			name:            "wait error",
			reuse:           false,
			maxWaitSeconds:  600,
			reportErr:       fmt.Errorf("HTTP 503"),
			wantWaitSeconds: 600,
			wantIps:         []string{"", "10.0.1.10", ""},
			wantErr:         true,
		},
		{
			name:            "wrong number of IPs",
			reuse:           false,
			maxWaitSeconds:  600,
			reportedIps:     []string{"10.0.0.10"},
			wantWaitSeconds: 600,
			wantIps:         []string{"", "10.0.1.10", ""},
			wantErr:         true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nets := currentNics()
			dhcpNicIndexes := []int{0, 2}
			var gotWaitSeconds int
			waitForIps := func(nicIndexes []int, maxWaitSeconds int) ([]string, bool, error) {
				if !slices.Equal(nicIndexes, dhcpNicIndexes) {
					t.Errorf("waited for NICs %v, want %v", nicIndexes, dhcpNicIndexes)
				}
				gotWaitSeconds = maxWaitSeconds
				return tt.reportedIps, tt.reportTimeout, tt.reportErr
			}

			gotTimedOut, err := setDhcpNicIps("test-vm", nets, tt.previousNics, tt.reuse, dhcpNicIndexes,
				tt.maxWaitSeconds, waitForIps)

			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tt.wantErr)
			}
			if gotWaitSeconds != tt.wantWaitSeconds {
				t.Errorf("waited %d seconds, want %d", gotWaitSeconds, tt.wantWaitSeconds)
			}
			if gotTimedOut != tt.wantTimedOut {
				t.Errorf("full wait timed out = %v, want %v", gotTimedOut, tt.wantTimedOut)
			}
			var gotIps []string
			for _, nic := range nets {
				gotIps = append(gotIps, nic["ip"].(string))
			}
			if !slices.Equal(gotIps, tt.wantIps) {
				t.Errorf("IPs = %v, want %v", gotIps, tt.wantIps)
			}
		})
	}
}
