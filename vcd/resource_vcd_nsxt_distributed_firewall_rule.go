package vcd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/validation"
	"github.com/vmware/go-vcloud-director/v2/govcd"
	"github.com/vmware/go-vcloud-director/v2/types/v56"
)

func resourceVcdNsxtDistributedFirewallRule() *schema.Resource {
	return &schema.Resource{
		CreateContext: resourceVcdNsxtDistributedFirewallRuleCreate,
		ReadContext:   resourceVcdNsxtDistributedFirewallRuleRead,
		UpdateContext: resourceVcdNsxtDistributedFirewallRuleUpdate,
		DeleteContext: resourceVcdNsxtDistributedFirewallRuleDelete,
		Importer: &schema.ResourceImporter{
			StateContext: resourceVcdNsxtDistributedFirewallRuleImport,
		},

		Schema: map[string]*schema.Schema{
			"org": {
				Type:     schema.TypeString,
				Optional: true,
				ForceNew: true,
				Description: "The name of organization to use, optional if defined at provider " +
					"level. Useful when connected as sysadmin working across different organizations",
			},
			"vdc_group_id": {
				Type:        schema.TypeString,
				Required:    true,
				ForceNew:    true,
				Description: "ID of VDC Group for Distributed Firewall",
			},
			"above_rule_id": {
				Type:        schema.TypeString,
				Optional:    true,
				ForceNew:    true,
				Description: "An optional firewall rule ID, to put new rule above during creation",
			},
			"name": {
				Type:        schema.TypeString,
				Required:    true,
				Description: "Firewall Rule name",
			},
			"description": {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Description is not shown in UI",
			},
			"comment": {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Comment that is shown next to rule in UI (VCD 10.3.2+)",
			},
			"direction": {
				Type:         schema.TypeString,
				Optional:     true,
				Description:  "Direction on which Firewall Rule applies (one of 'IN', 'OUT', 'IN_OUT')",
				Default:      "IN_OUT",
				ValidateFunc: validation.StringInSlice([]string{"IN", "OUT", "IN_OUT"}, false),
			},
			"ip_protocol": {
				Type:         schema.TypeString,
				Optional:     true,
				Description:  "Firewall Rule Protocol (one of 'IPV4', 'IPV6', 'IPV4_IPV6')",
				Default:      "IPV4_IPV6",
				ValidateFunc: validation.StringInSlice([]string{"IPV4", "IPV6", "IPV4_IPV6"}, false),
			},
			"action": {
				Type:         schema.TypeString,
				Required:     true,
				Description:  "Defines if the rule should 'ALLOW', 'DROP', 'REJECT' matching traffic",
				ValidateFunc: validation.StringInSlice([]string{"ALLOW", "DROP", "REJECT"}, false),
			},
			"enabled": {
				Type:        schema.TypeBool,
				Optional:    true,
				Default:     true,
				Description: "Defined if Firewall Rule is active",
			},
			"logging": {
				Type:        schema.TypeBool,
				Optional:    true,
				Default:     false,
				Description: "Defines if matching traffic should be logged",
			},
			"source_ids": {
				Type:        schema.TypeSet,
				Optional:    true,
				Description: "A set of Source Firewall Group IDs (IP Sets or Security Groups). Leaving it empty means 'Any'",
				Elem: &schema.Schema{
					Type: schema.TypeString,
				},
			},
			"destination_ids": {
				Type:        schema.TypeSet,
				Optional:    true,
				Description: "A set of Destination Firewall Group IDs (IP Sets or Security Groups). Leaving it empty means 'Any'",
				Elem: &schema.Schema{
					Type: schema.TypeString,
				},
			},
			"app_port_profile_ids": {
				Type:        schema.TypeSet,
				Optional:    true,
				Description: "A set of Application Port Profile IDs. Leaving it empty means 'Any'",
				Elem: &schema.Schema{
					Type: schema.TypeString,
				},
			},
			"network_context_profile_ids": {
				Type:        schema.TypeSet,
				Optional:    true,
				Description: "A set of Network Context Profile IDs. Leaving it empty means 'Any'",
				Elem: &schema.Schema{
					Type: schema.TypeString,
				},
			},
			"source_groups_excluded": {
				Type:        schema.TypeBool,
				Optional:    true,
				Default:     false,
				Description: "Reverses firewall matching for to match all except Source Groups specified in 'source_ids' (VCD 10.3.2+)",
			},
			"destination_groups_excluded": {
				Type:        schema.TypeBool,
				Optional:    true,
				Default:     false,
				Description: "Reverses firewall matching for to match all except Destinations Groups specified in 'destination_ids' (VCD 10.3.2+)",
			},
		},
	}
}

func resourceVcdNsxtDistributedFirewallRuleCreate(ctx context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	vcdClient := meta.(*VCDClient)
	vcdClient.lockParentVdcGroup(d)
	defer vcdClient.unlockParentVdcGroup(d)

	org, err := vcdClient.GetOrgFromResource(d)
	if err != nil {
		return diag.Errorf("[Distributed Firewall Rule create] error retrieving Org: %s", err)
	}

	vdcGroup, err := org.GetVdcGroupById(d.Get("vdc_group_id").(string))
	if err != nil {
		return diag.Errorf("[Distributed Firewall Rule create] error retrieving VDC Group: %s", err)
	}

	firewallRuleType, err := getDistributedFirewallRuleType(vcdClient, d, "create")
	if err != nil {
		return diag.Errorf("[Distributed Firewall Rule create] error getting Distributed Firewall Rule type: %s", err)
	}
	ruleId, err := createDistributedFirewallRuleWithVerification(ctx, vdcGroupDfwRuleApi{vdcGroup: vdcGroup},
		d.Get("above_rule_id").(string), firewallRuleType, dfwRuleCreateRetryDelay, newDfwRuleCreateMarker)
	if err != nil {
		// A rule that exists but could not be removed or configured is kept in state, so that Terraform keeps tracking it
		d.SetId(ruleId)
		return diag.Errorf("[Distributed Firewall Rule create] error setting Distributed Firewall Rule: %s", err)
	}

	d.SetId(ruleId)

	return readAfterWrite(ctx, d, meta, resourceVcdNsxtDistributedFirewallRuleRead, "Distributed Firewall Rule")
}

// dfwRuleCreateAttempts bounds how many times createDistributedFirewallRuleWithVerification writes a
// rule after a lost or misplaced update before giving up.
const dfwRuleCreateAttempts = 5

// dfwRuleVerifyReadAttempts bounds how many times the rule list is read to verify a rule that was written
const dfwRuleVerifyReadAttempts = 3

// dfwRuleCreateRetryDelay is the base delay between attempts. Attempt n waits n times this delay.
const dfwRuleCreateRetryDelay = 2 * time.Second

// dfwRuleCreateMarkerPrefix starts the description that marks a rule while it is being created
const dfwRuleCreateMarkerPrefix = "terraform-provider-vcd create "

// dfwRuleApi is the part of the VCD API that createDistributedFirewallRuleWithVerification uses. It
// exists so that the retry logic can be unit tested without VCD.
type dfwRuleApi interface {
	// listRules returns all Distributed Firewall Rules of the VDC Group, in order
	listRules() ([]*types.DistributedFirewallRule, error)
	// createRule writes the rule above aboveRuleId, or at the bottom when aboveRuleId is empty. It
	// returns the rule list as read back after the write, or nil when that is not available.
	createRule(aboveRuleId string, rule *types.DistributedFirewallRule) ([]*types.DistributedFirewallRule, error)
	// updateRule updates the single rule with ID rule.ID. It returns an error containing
	// govcd.ErrorEntityNotFound when the rule does not exist.
	updateRule(rule *types.DistributedFirewallRule) error
	// deleteRule deletes a single rule. It returns an error containing govcd.ErrorEntityNotFound when
	// the rule does not exist.
	deleteRule(id string) error
}

// vdcGroupDfwRuleApi implements dfwRuleApi for a VDC Group
type vdcGroupDfwRuleApi struct {
	vdcGroup *govcd.VdcGroup
}

func (api vdcGroupDfwRuleApi) listRules() ([]*types.DistributedFirewallRule, error) {
	dfw, err := api.vdcGroup.GetDistributedFirewall()
	if err != nil {
		return nil, err
	}
	if dfw.DistributedFirewallRuleContainer == nil {
		return nil, nil
	}
	return dfw.DistributedFirewallRuleContainer.Values, nil
}

func (api vdcGroupDfwRuleApi) createRule(aboveRuleId string, rule *types.DistributedFirewallRule) (rules []*types.DistributedFirewallRule, err error) {
	// After writing the rule list, CreateDistributedFirewallRule reads it back and picks the new rule
	// by its position. When a concurrent writer shortened the list in the meantime, that panics on an
	// index out of range. The returned rule is not used, as it may belong to that other writer, and
	// the caller finds the new rule itself, so the panic is turned into a write whose result is unknown.
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[DEBUG] [Distributed Firewall Rule create] recovered from panic in CreateDistributedFirewallRule, "+
				"the rule list was likely changed concurrently: %v", r)
			rules, err = nil, nil
		}
	}()
	dfw, _, err := api.vdcGroup.CreateDistributedFirewallRule(aboveRuleId, rule)
	if err != nil {
		return nil, err
	}
	if dfw == nil || dfw.DistributedFirewallRuleContainer == nil {
		return nil, nil
	}
	return dfw.DistributedFirewallRuleContainer.Values, nil
}

func (api vdcGroupDfwRuleApi) updateRule(rule *types.DistributedFirewallRule) error {
	existingRule, err := api.vdcGroup.GetDistributedFirewallRuleById(rule.ID)
	if err != nil {
		return err
	}
	// An update must include the current version of the rule, or VCD rejects it
	ruleWithVersion := *rule
	ruleWithVersion.Version = existingRule.Rule.Version
	_, err = existingRule.Update(&ruleWithVersion)
	return err
}

func (api vdcGroupDfwRuleApi) deleteRule(id string) error {
	rule, err := api.vdcGroup.GetDistributedFirewallRuleById(id)
	if err != nil {
		return err
	}
	return rule.Delete()
}

// newDfwRuleCreateMarker returns a description that uniquely marks a rule while it is being created
func newDfwRuleCreateMarker() (string, error) {
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return "", fmt.Errorf("error generating rule marker: %s", err)
	}
	return dfwRuleCreateMarkerPrefix + hex.EncodeToString(random), nil
}

// createDistributedFirewallRuleWithVerification creates a Distributed Firewall Rule and confirms
// that it landed in the requested position. It returns the ID of the new rule.
//
// CreateDistributedFirewallRule reads the *entire* rule list of the VDC Group, inserts the new rule
// and writes the whole list back. There is no compare-and-swap on that endpoint, and the
// 'lockParentVdcGroup' mutex only serializes writers within this provider process. A writer in
// another process (for example another team's pipeline using the same VDC Group) can overwrite the
// list at the same time, which drops the new rule or leaves it below 'above_rule_id'.
//
// VCD assigns rule IDs, and the rule returned by CreateDistributedFirewallRule is picked by position
// from a list that a concurrent writer may already have changed, so it can be someone else's rule.
// Rule names are not unique either. The rule is therefore written with a unique marker as its
// description, and identified by that marker. Only a rule carrying the marker is ever deleted.
// Once the rule is in place, its real configuration, including the description, is written to that
// single rule.
//
// When the rule is missing, or is not above 'above_rule_id', it is removed and the write is retried.
// When the rule exists but cannot be removed or configured, its ID is returned together with an
// error, so that Terraform keeps tracking it.
func createDistributedFirewallRuleWithVerification(ctx context.Context, api dfwRuleApi, aboveRuleId string,
	rule *types.DistributedFirewallRule, retryDelay time.Duration, newMarker func() (string, error)) (string, error) {
	var lastProblem string
	for attempt := 1; attempt <= dfwRuleCreateAttempts; attempt++ {
		if attempt > 1 {
			if err := sleepWithContext(ctx, time.Duration(attempt-1)*retryDelay); err != nil {
				return "", fmt.Errorf("stopped retrying after %d attempts (%s): %s", attempt-1, lastProblem, err)
			}
		}

		marker, err := newMarker()
		if err != nil {
			return "", err
		}
		markedRule := *rule
		markedRule.ID = ""
		markedRule.Description = marker

		rulesAfter, createErr := api.createRule(aboveRuleId, &markedRule)
		if createErr != nil || rulesAfter == nil {
			// The write may have succeeded even when it reported an error, for example when reading
			// the rules back failed. Read the rules to find out.
			var listErr error
			rulesAfter, listErr = listDfwRulesWithRetry(ctx, api, retryDelay)
			if listErr != nil {
				if createErr != nil {
					return "", fmt.Errorf("%s. The rules could not be read to check whether rule '%s' was created "+
						"anyway, check the VDC Group for a rule with description '%s': %s", createErr, rule.Name, marker, listErr)
				}
				return "", fmt.Errorf("rule '%s' was written but could not be verified, check the VDC Group for a "+
					"rule with description '%s' before retrying: %s", rule.Name, marker, listErr)
			}
		}

		var newRuleIds []string
		for _, existingRule := range rulesAfter {
			if existingRule.Description == marker {
				newRuleIds = append(newRuleIds, existingRule.ID)
			}
		}

		switch {
		case len(newRuleIds) == 0 && createErr != nil:
			return "", createErr
		case len(newRuleIds) == 0:
			lastProblem = fmt.Sprintf("rule '%s' was not found after create", rule.Name)
		case len(newRuleIds) > 1:
			// Cannot happen as the marker is unique, but never delete rules that are not certainly ours
			return "", fmt.Errorf("found %d rules with description '%s' (%s) after create. None of them were removed",
				len(newRuleIds), marker, strings.Join(newRuleIds, ", "))
		case dfwRuleIsAbove(rulesAfter, newRuleIds[0], aboveRuleId):
			newRuleId := newRuleIds[0]
			if createErr != nil {
				log.Printf("[DEBUG] [Distributed Firewall Rule create] rule '%s' (%s) was created although the "+
					"create reported an error: %s", rule.Name, newRuleId, createErr)
			}
			configuredRule := *rule
			configuredRule.ID = newRuleId
			err = api.updateRule(&configuredRule)
			if err == nil {
				return newRuleId, nil
			}
			if !govcd.ContainsNotFound(err) {
				return newRuleId, fmt.Errorf("rule '%s' (%s) was created, but its configuration could not be "+
					"applied: %s", rule.Name, newRuleId, err)
			}
			// Another writer removed the rule after it was verified, which is another lost update
			lastProblem = fmt.Sprintf("rule '%s' (%s) was removed before its configuration could be applied",
				rule.Name, newRuleId)
		default:
			newRuleId := newRuleIds[0]
			lastProblem = fmt.Sprintf("rule '%s' (%s) was not above rule '%s' after create", rule.Name, newRuleId, aboveRuleId)
			err = api.deleteRule(newRuleId)
			if err != nil && !govcd.ContainsNotFound(err) {
				return newRuleId, fmt.Errorf("%s and could not be removed: %s", lastProblem, err)
			}
		}

		log.Printf("[DEBUG] [Distributed Firewall Rule create] attempt %d/%d: %s. A concurrent writer likely "+
			"overwrote the rule list. Retrying.", attempt, dfwRuleCreateAttempts, lastProblem)
	}

	return "", fmt.Errorf("gave up after %d attempts: %s", dfwRuleCreateAttempts, lastProblem)
}

// listDfwRulesWithRetry reads the rule list, retrying when the read fails
func listDfwRulesWithRetry(ctx context.Context, api dfwRuleApi, retryDelay time.Duration) ([]*types.DistributedFirewallRule, error) {
	var err error
	for attempt := 1; attempt <= dfwRuleVerifyReadAttempts; attempt++ {
		if attempt > 1 {
			if sleepErr := sleepWithContext(ctx, retryDelay); sleepErr != nil {
				return nil, fmt.Errorf("%s (%s)", err, sleepErr)
			}
		}
		var rules []*types.DistributedFirewallRule
		rules, err = api.listRules()
		if err == nil {
			return rules, nil
		}
	}
	return nil, err
}

// dfwRuleIsAbove reports whether 'ruleId' is in 'rules' and, when 'aboveRuleId' is set, whether it
// comes before 'aboveRuleId'
func dfwRuleIsAbove(rules []*types.DistributedFirewallRule, ruleId, aboveRuleId string) bool {
	ruleIndex := -1
	aboveRuleIndex := -1
	for index, rule := range rules {
		if rule.ID == ruleId {
			ruleIndex = index
		}
		if aboveRuleId != "" && rule.ID == aboveRuleId {
			aboveRuleIndex = index
		}
	}

	if ruleIndex == -1 {
		return false
	}
	if aboveRuleId == "" {
		return true
	}
	return aboveRuleIndex != -1 && ruleIndex < aboveRuleIndex
}

// sleepWithContext waits for the given duration, or returns an error when the context is done first
func sleepWithContext(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func resourceVcdNsxtDistributedFirewallRuleUpdate(ctx context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	vcdClient := meta.(*VCDClient)
	vcdClient.lockParentVdcGroup(d)
	defer vcdClient.unlockParentVdcGroup(d)

	org, err := vcdClient.GetOrgFromResource(d)
	if err != nil {
		return diag.Errorf("[Distributed Firewall Rule update] error retrieving Org: %s", err)
	}

	vdcGroup, err := org.GetVdcGroupById(d.Get("vdc_group_id").(string))
	if err != nil {
		return diag.Errorf("[Distributed Firewall Rule update] error retrieving VDC Group: %s", err)
	}

	rule, err := vdcGroup.GetDistributedFirewallRuleById(d.Id())
	if err != nil {
		return diag.Errorf("[Distributed Firewall Rule update] error retrieving Firewall Rule By ID: %s", err)
	}

	firewallRuleType, err := getDistributedFirewallRuleType(vcdClient, d, "create")
	if err != nil {
		return diag.Errorf("[Distributed Firewall Rule update] error getting Distributed Firewall Rule type: %s", err)
	}

	firewallRuleType.ID = rule.Rule.ID
	// An update must include the current version of the rule, or VCD rejects it
	firewallRuleType.Version = rule.Rule.Version
	_, err = rule.Update(firewallRuleType)
	if err != nil {
		return diag.Errorf("[Distributed Firewall Rule update] errorupdating Distributed Firewall Rule: %s", err)
	}

	return resourceVcdNsxtDistributedFirewallRuleRead(ctx, d, meta)
}

func resourceVcdNsxtDistributedFirewallRuleRead(_ context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	vcdClient := meta.(*VCDClient)

	org, err := vcdClient.GetOrgFromResource(d)
	if err != nil {
		return diag.Errorf("[Distributed Firewall Rule read] error retrieving Org: %s", err)
	}

	vdcGroup, err := org.GetVdcGroupById(d.Get("vdc_group_id").(string))
	if err != nil {
		return diag.Errorf("[Distributed Firewall Rule read] error retrieving VDC Group: %s", err)
	}

	rule, err := vdcGroup.GetDistributedFirewallRuleById(d.Id())
	if err != nil {
		if govcd.ContainsNotFound(err) {
			d.SetId("")
		}
		return diag.Errorf("[Distributed Firewall Rule read] error retrieving Firewall Rule By ID: %s", err)
	}

	err = setDistributedFirewallRuleData(rule.Rule, d)
	if err != nil {
		return diag.Errorf("error storing data to state: %s", err)
	}

	return nil
}

func resourceVcdNsxtDistributedFirewallRuleDelete(_ context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	vcdClient := meta.(*VCDClient)
	vcdClient.lockParentVdcGroup(d)
	defer vcdClient.unlockParentVdcGroup(d)

	org, err := vcdClient.GetOrgFromResource(d)
	if err != nil {
		return diag.Errorf("[Distributed Firewall Rule delete] error retrieving Org: %s", err)
	}

	vdcGroup, err := org.GetVdcGroupById(d.Get("vdc_group_id").(string))
	if err != nil {
		return diag.Errorf("[Distributed Firewall Rule delete] error retrieving VDC Group: %s", err)
	}

	// Get existing rule
	rule, err := vdcGroup.GetDistributedFirewallRuleById(d.Id())
	if err != nil {
		return diag.Errorf("[Distributed Firewall Rule delete] error retrieving Firewall Rule By ID: %s", err)
	}

	err = rule.Delete()
	if err != nil {
		return diag.Errorf("[Distributed Firewall Rule delete] error deleting Firewall Rule By ID: %s", err)
	}

	return nil
}

func resourceVcdNsxtDistributedFirewallRuleImport(_ context.Context, d *schema.ResourceData, meta interface{}) ([]*schema.ResourceData, error) {
	log.Printf("[TRACE] NSX-T Distributed Firewall Rule import initiated")

	resourceURI := strings.Split(d.Id(), ImportSeparator)
	if len(resourceURI) != 3 {
		return nil, fmt.Errorf("resource name must be specified as org-name.vdc-group-name.fw-rule-name")
	}

	orgName, vdcGroupName, fwRuleName := resourceURI[0], resourceURI[1], resourceURI[2]

	vcdClient := meta.(*VCDClient)
	adminOrg, err := vcdClient.GetAdminOrg(orgName)
	if err != nil {
		return nil, fmt.Errorf("[Distributed Firewall Rule Import] error retrieving org %s: %s", orgName, err)
	}

	vdcGroup, err := adminOrg.GetVdcGroupByName(vdcGroupName)
	if err != nil {
		return nil, fmt.Errorf("[Distributed Firewall Rule Import] error importing VDC group item: %s", err)
	}

	fwRule, err := vdcGroup.GetDistributedFirewallRuleByName(fwRuleName)
	if err != nil {
		return nil, fmt.Errorf("could not find Distributed Firewall Rule by Name: %s", err)
	}

	d.SetId(fwRule.Rule.ID)
	dSet(d, "org", orgName)
	dSet(d, "vdc_group_id", vdcGroup.VdcGroup.Id)

	return []*schema.ResourceData{d}, nil
}

func getDistributedFirewallRuleType(vcdClient *VCDClient, d *schema.ResourceData, operation string) (*types.DistributedFirewallRule, error) {
	ressss := &types.DistributedFirewallRule{
		Name:        d.Get("name").(string),
		Description: d.Get("description").(string),
		ActionValue: d.Get("action").(string),
		Enabled:     d.Get("enabled").(bool),
		IpProtocol:  d.Get("ip_protocol").(string),
		Logging:     d.Get("logging").(bool),
		Direction:   d.Get("direction").(string),
		Version:     nil,
	}

	sourceGroupIds := convertSchemaSetToSliceOfStrings(d.Get("source_ids").(*schema.Set))
	ressss.SourceFirewallGroups = convertSliceOfStringsToOpenApiReferenceIds(sourceGroupIds)

	destinationGroupIds := convertSchemaSetToSliceOfStrings(d.Get("destination_ids").(*schema.Set))
	ressss.DestinationFirewallGroups = convertSliceOfStringsToOpenApiReferenceIds(destinationGroupIds)

	appPortProfileIds := convertSchemaSetToSliceOfStrings(d.Get("app_port_profile_ids").(*schema.Set))
	ressss.ApplicationPortProfiles = convertSliceOfStringsToOpenApiReferenceIds(appPortProfileIds)

	networkContextPortProfileIds := convertSchemaSetToSliceOfStrings(d.Get("network_context_profile_ids").(*schema.Set))
	ressss.NetworkContextProfiles = convertSliceOfStringsToOpenApiReferenceIds(networkContextPortProfileIds)

	comment := d.Get("comment").(string)
	sourceGroupsExcluded := d.Get("source_groups_excluded").(bool)
	destinationGroupsExcluded := d.Get("destination_groups_excluded").(bool)
	if vcdClient.Client.APIVCDMaxVersionIs(">= 36.2") {
		ressss.Comments = comment

		if sourceGroupsExcluded {
			ressss.SourceGroupsExcluded = &sourceGroupsExcluded
		}

		if destinationGroupsExcluded {
			ressss.DestinationGroupsExcluded = &destinationGroupsExcluded
		}
	} else {
		if comment != "" {
			return nil, fmt.Errorf("field 'comment' can only be set in VCD 10.3.2+")
		}

		// Two below checks will only throw an error if 'true' value has been set. False
		// will be ignored (when either set, or not set at all), because the only somewhat
		// reliable way is to use d.GetOkExists which has been deprecated in SDK with no
		// reliable replacement. There is no real need to use it here so just leaving one
		// less place to fix in future if d.GetOkExists is removed from SDK.
		if sourceGroupsExcluded {
			return nil, fmt.Errorf("field 'source_groups_excluded' can only be enabled in VCD 10.3.2+")
		}

		if destinationGroupsExcluded {
			return nil, fmt.Errorf("field 'source_groups_excluded' can only be enabled in VCD 10.3.2+")
		}
	}

	return ressss, nil
}

func setDistributedFirewallRuleData(dfwRule *types.DistributedFirewallRule, d *schema.ResourceData) error {
	dSet(d, "name", dfwRule.Name)
	dSet(d, "description", dfwRule.Description)
	dSet(d, "comment", dfwRule.Comments)
	dSet(d, "action", dfwRule.ActionValue)
	dSet(d, "enabled", dfwRule.Enabled)
	dSet(d, "ip_protocol", dfwRule.IpProtocol)
	dSet(d, "direction", dfwRule.Direction)
	dSet(d, "logging", dfwRule.Logging)
	dSet(d, "source_groups_excluded", dfwRule.SourceGroupsExcluded)
	dSet(d, "destination_groups_excluded", dfwRule.DestinationGroupsExcluded)

	sourceSlice := extractIdsFromOpenApiReferences(dfwRule.SourceFirewallGroups)
	sourceSet := convertStringsToTypeSet(sourceSlice)
	err := d.Set("source_ids", sourceSet)
	if err != nil {
		return fmt.Errorf("error storing 'source_ids':%s", err)
	}

	destinationSlice := extractIdsFromOpenApiReferences(dfwRule.DestinationFirewallGroups)
	destinationSet := convertStringsToTypeSet(destinationSlice)
	err = d.Set("destination_ids", destinationSet)
	if err != nil {
		return fmt.Errorf("error storing 'destination_ids':%s", err)
	}

	appPortProfileSlice := extractIdsFromOpenApiReferences(dfwRule.ApplicationPortProfiles)
	appPortProfileSet := convertStringsToTypeSet(appPortProfileSlice)
	err = d.Set("app_port_profile_ids", appPortProfileSet)
	if err != nil {
		return fmt.Errorf("error storing 'app_port_profile_ids':%s", err)
	}

	netContextProfileSlice := extractIdsFromOpenApiReferences(dfwRule.NetworkContextProfiles)
	netPortProfileSet := convertStringsToTypeSet(netContextProfileSlice)
	err = d.Set("network_context_profile_ids", netPortProfileSet)
	if err != nil {
		return fmt.Errorf("error storing 'network_context_profile_ids':%s", err)
	}

	return nil
}
