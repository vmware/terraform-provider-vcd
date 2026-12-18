//go:build unit || ALL

package vcd

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vmware/go-vcloud-director/v2/govcd"
	"github.com/vmware/go-vcloud-director/v2/types/v56"
)

// fakeDfwRuleApi is an in-memory dfwRuleApi. afterCreate runs right after each write, before the rule
// list is read back, to simulate another writer changing the list at the same time.
type fakeDfwRuleApi struct {
	rules       []*types.DistributedFirewallRule
	nextId      int
	afterCreate func(api *fakeDfwRuleApi, attempt int)
	// createErr is returned without writing the rule
	createErr error
	// readBackErr is returned after writing the rule, as when reading the rules back fails
	readBackErr error
	// noReadBack makes createRule return no rule list, as after a recovered panic
	noReadBack bool
	updateErr  error
	// beforeUpdate runs before each update, to simulate another writer changing the list in between
	beforeUpdate func(api *fakeDfwRuleApi)
	deleteErr    error
	// listErrs holds the result of successive listRules calls; once it is empty, listRules succeeds
	listErrs []error

	creates   int
	updatedId []string
	deletedId []string
}

func (api *fakeDfwRuleApi) listRules() ([]*types.DistributedFirewallRule, error) {
	if len(api.listErrs) > 0 {
		err := api.listErrs[0]
		api.listErrs = api.listErrs[1:]
		if err != nil {
			return nil, err
		}
	}
	return api.clone(), nil
}

func (api *fakeDfwRuleApi) createRule(aboveRuleId string, rule *types.DistributedFirewallRule) ([]*types.DistributedFirewallRule, error) {
	if api.createErr != nil {
		return nil, api.createErr
	}
	api.creates++
	api.nextId++
	newRule := *rule
	newRule.ID = fmt.Sprintf("new-%d", api.nextId)
	position := len(api.rules)
	if aboveRuleId != "" {
		position = api.index(aboveRuleId)
		if position == -1 {
			return nil, fmt.Errorf("specified above rule ID '%s' does not exist", aboveRuleId)
		}
	}
	api.rules = slices.Insert(api.rules, position, &newRule)
	if api.afterCreate != nil {
		api.afterCreate(api, api.creates)
	}
	if api.readBackErr != nil {
		return nil, api.readBackErr
	}
	if api.noReadBack {
		return nil, nil
	}
	return api.clone(), nil
}

func (api *fakeDfwRuleApi) updateRule(rule *types.DistributedFirewallRule) error {
	if api.beforeUpdate != nil {
		api.beforeUpdate(api)
		api.beforeUpdate = nil
	}
	if api.updateErr != nil {
		return api.updateErr
	}
	index := api.index(rule.ID)
	if index == -1 {
		return fmt.Errorf("rule %s: %s", rule.ID, govcd.ErrorEntityNotFound)
	}
	api.updatedId = append(api.updatedId, rule.ID)
	updatedRule := *rule
	api.rules[index] = &updatedRule
	return nil
}

func (api *fakeDfwRuleApi) deleteRule(id string) error {
	if api.deleteErr != nil {
		return api.deleteErr
	}
	index := api.index(id)
	if index == -1 {
		return fmt.Errorf("rule %s: %s", id, govcd.ErrorEntityNotFound)
	}
	api.deletedId = append(api.deletedId, id)
	api.rules = slices.Delete(api.rules, index, index+1)
	return nil
}

func (api *fakeDfwRuleApi) clone() []*types.DistributedFirewallRule {
	var rules []*types.DistributedFirewallRule
	for _, rule := range api.rules {
		ruleCopy := *rule
		rules = append(rules, &ruleCopy)
	}
	return rules
}

func (api *fakeDfwRuleApi) index(id string) int {
	return slices.IndexFunc(api.rules, func(rule *types.DistributedFirewallRule) bool { return rule.ID == id })
}

// summary returns the rules as "ID:name:description"
func (api *fakeDfwRuleApi) summary() []string {
	var rules []string
	for _, rule := range api.rules {
		rules = append(rules, rule.ID+":"+rule.Name+":"+rule.Description)
	}
	return rules
}

func dfwRules(ids ...string) []*types.DistributedFirewallRule {
	var rules []*types.DistributedFirewallRule
	for _, id := range ids {
		rules = append(rules, &types.DistributedFirewallRule{ID: id, Name: "rule " + id})
	}
	return rules
}

// replaceByOtherWriter simulates another writer that read the list before our write and wrote it
// back after, replacing our new rule with a rule of its own with the given name
func replaceByOtherWriter(name string) func(api *fakeDfwRuleApi, attempt int) {
	return func(api *fakeDfwRuleApi, attempt int) {
		for index, rule := range api.rules {
			if rule.ID == fmt.Sprintf("new-%d", attempt) {
				api.rules[index] = &types.DistributedFirewallRule{ID: "other-" + rule.ID, Name: name}
			}
		}
	}
}

// onFirstAttempt runs change only after the first write
func onFirstAttempt(change func(api *fakeDfwRuleApi, attempt int)) func(api *fakeDfwRuleApi, attempt int) {
	return func(api *fakeDfwRuleApi, attempt int) {
		if attempt == 1 {
			change(api, attempt)
		}
	}
}

// moveToBottom simulates another writer that moved our first rule to the bottom of the list, below
// the rule it was created above
func moveToBottom(api *fakeDfwRuleApi, _ int) {
	moveToBottomById(api, "new-1")
}

// moveToBottomById moves the rule with the given ID to the bottom of the list
func moveToBottomById(api *fakeDfwRuleApi, id string) {
	index := api.index(id)
	rule := api.rules[index]
	api.rules = append(slices.Delete(api.rules, index, index+1), rule)
}

// Test_createDistributedFirewallRuleWithVerification checks how a Distributed Firewall Rule create
// recovers from concurrent writers to the same VDC Group rule list
func Test_createDistributedFirewallRuleWithVerification(t *testing.T) {
	someError := fmt.Errorf("HTTP 503 Service Unavailable")

	tests := []struct {
		name        string
		api         *fakeDfwRuleApi
		aboveRuleId string
		markerErr   error
		// cancelled runs the create with a context that is already cancelled
		cancelled bool

		wantId      string
		wantErr     string
		wantCreates int
		wantUpdated []string
		wantDeleted []string
		wantRules   []string
	}{
		{
			name:        "created at the bottom",
			api:         &fakeDfwRuleApi{rules: dfwRules("a", "b")},
			wantId:      "new-1",
			wantCreates: 1,
			wantUpdated: []string{"new-1"},
			wantRules:   []string{"a:rule a:", "b:rule b:", "new-1:my rule:my description"},
		},
		{
			name:        "created above rule",
			api:         &fakeDfwRuleApi{rules: dfwRules("a", "deny-all")},
			aboveRuleId: "deny-all",
			wantId:      "new-1",
			wantCreates: 1,
			wantUpdated: []string{"new-1"},
			wantRules:   []string{"a:rule a:", "new-1:my rule:my description", "deny-all:rule deny-all:"},
		},
		{
			name: "lost update is retried and the other writer's rule is kept",
			api: &fakeDfwRuleApi{
				rules:       dfwRules("a", "deny-all"),
				afterCreate: onFirstAttempt(replaceByOtherWriter("other team rule")),
			},
			aboveRuleId: "deny-all",
			wantId:      "new-2",
			wantCreates: 2,
			wantUpdated: []string{"new-2"},
			wantRules: []string{"a:rule a:", "other-new-1:other team rule:", "new-2:my rule:my description",
				"deny-all:rule deny-all:"},
		},
		{
			name: "other writer's rule with the same name is not taken over",
			api: &fakeDfwRuleApi{
				rules:       dfwRules("a", "deny-all"),
				afterCreate: onFirstAttempt(replaceByOtherWriter("my rule")),
			},
			aboveRuleId: "deny-all",
			wantId:      "new-2",
			wantCreates: 2,
			wantUpdated: []string{"new-2"},
			wantRules: []string{"a:rule a:", "other-new-1:my rule:", "new-2:my rule:my description",
				"deny-all:rule deny-all:"},
		},
		{
			name: "other writer's rule with the same name below the anchor is not removed",
			api: &fakeDfwRuleApi{
				rules: dfwRules("a", "deny-all"),
				afterCreate: onFirstAttempt(func(api *fakeDfwRuleApi, attempt int) {
					replaceByOtherWriter("my rule")(api, attempt)
					moveToBottomById(api, "other-new-1")
				}),
			},
			aboveRuleId: "deny-all",
			wantId:      "new-2",
			wantCreates: 2,
			wantUpdated: []string{"new-2"},
			wantRules: []string{"a:rule a:", "new-2:my rule:my description", "deny-all:rule deny-all:",
				"other-new-1:my rule:"},
		},
		{
			name: "same name rule added at the same time is ignored",
			api: &fakeDfwRuleApi{
				rules: dfwRules("a"),
				afterCreate: func(api *fakeDfwRuleApi, _ int) {
					api.rules = append(api.rules, &types.DistributedFirewallRule{ID: "other", Name: "my rule"})
				},
			},
			wantId:      "new-1",
			wantCreates: 1,
			wantUpdated: []string{"new-1"},
			wantRules:   []string{"a:rule a:", "new-1:my rule:my description", "other:my rule:"},
		},
		{
			name:        "misplaced rule is removed and retried",
			api:         &fakeDfwRuleApi{rules: dfwRules("a", "deny-all"), afterCreate: onFirstAttempt(moveToBottom)},
			aboveRuleId: "deny-all",
			wantId:      "new-2",
			wantCreates: 2,
			wantUpdated: []string{"new-2"},
			wantDeleted: []string{"new-1"},
			wantRules:   []string{"a:rule a:", "new-2:my rule:my description", "deny-all:rule deny-all:"},
		},
		{
			name: "misplaced rule that is already gone is not an error",
			api: &fakeDfwRuleApi{
				rules:       dfwRules("a", "deny-all"),
				afterCreate: onFirstAttempt(moveToBottom),
				deleteErr:   fmt.Errorf("rule new-1: %s", govcd.ErrorEntityNotFound),
			},
			aboveRuleId: "deny-all",
			wantId:      "new-2",
			wantCreates: 2,
			wantUpdated: []string{"new-2"},
			// the fake does not remove the rule when it reports it as not found
			wantRules: []string{"a:rule a:", "new-2:my rule:my description", "deny-all:rule deny-all:",
				"new-1:my rule:marker-1"},
		},
		{
			name: "misplaced rule that cannot be removed is returned with an error",
			api: &fakeDfwRuleApi{
				rules:       dfwRules("a", "deny-all"),
				afterCreate: onFirstAttempt(moveToBottom),
				deleteErr:   someError,
			},
			aboveRuleId: "deny-all",
			wantId:      "new-1",
			wantErr:     "was not above rule 'deny-all' after create and could not be removed: HTTP 503",
			wantCreates: 1,
			wantRules:   []string{"a:rule a:", "deny-all:rule deny-all:", "new-1:my rule:marker-1"},
		},
		{
			name:        "rule that cannot be configured is returned with an error",
			api:         &fakeDfwRuleApi{rules: dfwRules("a"), updateErr: someError},
			wantId:      "new-1",
			wantErr:     "rule 'my rule' (new-1) was created, but its configuration could not be applied: HTTP 503",
			wantCreates: 1,
			wantRules:   []string{"a:rule a:", "new-1:my rule:marker-1"},
		},
		{
			name: "rule removed before it is configured is retried",
			api: &fakeDfwRuleApi{
				rules: dfwRules("a", "deny-all"),
				beforeUpdate: func(api *fakeDfwRuleApi) {
					// another writer wrote back a list without our rule
					api.rules = slices.DeleteFunc(api.rules, func(rule *types.DistributedFirewallRule) bool {
						return rule.ID == "new-1"
					})
				},
			},
			aboveRuleId: "deny-all",
			wantId:      "new-2",
			wantCreates: 2,
			wantUpdated: []string{"new-2"},
			wantRules:   []string{"a:rule a:", "new-2:my rule:my description", "deny-all:rule deny-all:"},
		},
		{
			name:        "write that reported an error is found",
			api:         &fakeDfwRuleApi{rules: dfwRules("a"), readBackErr: someError},
			wantId:      "new-1",
			wantCreates: 1,
			wantUpdated: []string{"new-1"},
			wantRules:   []string{"a:rule a:", "new-1:my rule:my description"},
		},
		{
			name: "verification read is retried",
			api: &fakeDfwRuleApi{
				rules:      dfwRules("a"),
				noReadBack: true,
				listErrs:   []error{someError, someError},
			},
			wantId:      "new-1",
			wantCreates: 1,
			wantUpdated: []string{"new-1"},
			wantRules:   []string{"a:rule a:", "new-1:my rule:my description"},
		},
		{
			name: "verification reads keep failing",
			api: &fakeDfwRuleApi{
				rules:      dfwRules("a"),
				noReadBack: true,
				listErrs:   []error{someError, someError, someError},
			},
			wantErr:     "rule 'my rule' was written but could not be verified, check the VDC Group for a rule with description 'marker-1'",
			wantCreates: 1,
			wantRules:   []string{"a:rule a:", "new-1:my rule:marker-1"},
		},
		{
			name: "write that reported an error cannot be verified",
			api: &fakeDfwRuleApi{
				rules:       dfwRules("a"),
				readBackErr: someError,
				listErrs:    []error{someError, someError, someError},
			},
			wantErr:     "check the VDC Group for a rule with description 'marker-1'",
			wantCreates: 1,
			wantRules:   []string{"a:rule a:", "new-1:my rule:marker-1"},
		},
		{
			name: "gives up after all attempts",
			api: &fakeDfwRuleApi{
				rules:       dfwRules("a"),
				afterCreate: replaceByOtherWriter("other team rule"),
			},
			wantErr:     fmt.Sprintf("gave up after %d attempts: rule 'my rule' was not found after create", dfwRuleCreateAttempts),
			wantCreates: dfwRuleCreateAttempts,
			wantRules: []string{"a:rule a:", "other-new-1:other team rule:", "other-new-2:other team rule:",
				"other-new-3:other team rule:", "other-new-4:other team rule:", "other-new-5:other team rule:"},
		},
		{
			name: "cancelled context stops retrying",
			api: &fakeDfwRuleApi{
				rules:       dfwRules("a"),
				afterCreate: replaceByOtherWriter("other team rule"),
			},
			cancelled:   true,
			wantErr:     "stopped retrying after 1 attempts (rule 'my rule' was not found after create): context canceled",
			wantCreates: 1,
			wantRules:   []string{"a:rule a:", "other-new-1:other team rule:"},
		},
		{
			name:        "create error is returned",
			api:         &fakeDfwRuleApi{rules: dfwRules("a"), createErr: someError},
			wantErr:     "HTTP 503",
			wantCreates: 0,
			wantRules:   []string{"a:rule a:"},
		},
		{
			name:        "create error that cannot be checked is returned",
			api:         &fakeDfwRuleApi{rules: dfwRules("a"), createErr: someError, listErrs: []error{someError, someError, someError}},
			wantErr:     "HTTP 503 Service Unavailable. The rules could not be read to check whether rule 'my rule' was created anyway",
			wantCreates: 0,
			wantRules:   []string{"a:rule a:"},
		},
		{
			name:        "marker error is returned",
			api:         &fakeDfwRuleApi{rules: dfwRules("a")},
			markerErr:   fmt.Errorf("no randomness"),
			wantErr:     "no randomness",
			wantCreates: 0,
			wantRules:   []string{"a:rule a:"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			retryDelay := time.Duration(0)
			if tt.cancelled {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				// a delay that would make the test hang if the cancelled context were not honoured
				retryDelay = time.Hour
			}
			markers := 0
			newMarker := func() (string, error) {
				if tt.markerErr != nil {
					return "", tt.markerErr
				}
				markers++
				return fmt.Sprintf("marker-%d", markers), nil
			}

			gotId, err := createDistributedFirewallRuleWithVerification(ctx, tt.api, tt.aboveRuleId,
				&types.DistributedFirewallRule{Name: "my rule", Description: "my description"}, retryDelay, newMarker)

			if tt.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %s", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("error = %v, want error containing %q", err, tt.wantErr)
			}
			if gotId != tt.wantId {
				t.Errorf("ID = %q, want %q", gotId, tt.wantId)
			}
			if tt.api.creates != tt.wantCreates {
				t.Errorf("creates = %d, want %d", tt.api.creates, tt.wantCreates)
			}
			if !slices.Equal(tt.api.updatedId, tt.wantUpdated) {
				t.Errorf("updated = %v, want %v", tt.api.updatedId, tt.wantUpdated)
			}
			if !slices.Equal(tt.api.deletedId, tt.wantDeleted) {
				t.Errorf("deleted = %v, want %v", tt.api.deletedId, tt.wantDeleted)
			}
			if !slices.Equal(tt.api.summary(), tt.wantRules) {
				t.Errorf("rules = %v, want %v", tt.api.summary(), tt.wantRules)
			}
		})
	}
}

// Test_newDfwRuleCreateMarker checks that rule markers are unique
func Test_newDfwRuleCreateMarker(t *testing.T) {
	seen := make(map[string]bool)
	for range 100 {
		marker, err := newDfwRuleCreateMarker()
		if err != nil {
			t.Fatalf("unexpected error: %s", err)
		}
		if !strings.HasPrefix(marker, dfwRuleCreateMarkerPrefix) {
			t.Errorf("marker %q does not start with %q", marker, dfwRuleCreateMarkerPrefix)
		}
		if seen[marker] {
			t.Fatalf("marker %q was generated twice", marker)
		}
		seen[marker] = true
	}
}

// Test_dfwRuleIsAbove checks the position check of a newly created Distributed Firewall Rule
func Test_dfwRuleIsAbove(t *testing.T) {
	rules := dfwRules("a", "b", "c")
	tests := []struct {
		name        string
		ruleId      string
		aboveRuleId string
		want        bool
	}{
		{name: "present without anchor", ruleId: "c", want: true},
		{name: "missing without anchor", ruleId: "x", want: false},
		{name: "above anchor", ruleId: "a", aboveRuleId: "c", want: true},
		{name: "directly above anchor", ruleId: "b", aboveRuleId: "c", want: true},
		{name: "below anchor", ruleId: "c", aboveRuleId: "a", want: false},
		{name: "is the anchor", ruleId: "b", aboveRuleId: "b", want: false},
		{name: "anchor missing", ruleId: "a", aboveRuleId: "x", want: false},
		{name: "rule missing", ruleId: "x", aboveRuleId: "c", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := dfwRuleIsAbove(rules, tt.ruleId, tt.aboveRuleId); got != tt.want {
				t.Errorf("dfwRuleIsAbove() = %v, want %v", got, tt.want)
			}
		})
	}
}
