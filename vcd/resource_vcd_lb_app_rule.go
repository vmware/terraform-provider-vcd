package vcd

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/vmware/go-vcloud-director/v2/govcd"
	"github.com/vmware/go-vcloud-director/v2/types/v56"
)

func resourceVcdLBAppRule() *schema.Resource {
	return &schema.Resource{
		CreateContext: resourceVcdLBAppRuleCreate,
		ReadContext:   resourceVcdLBAppRuleRead,
		UpdateContext: resourceVcdLBAppRuleUpdate,
		DeleteContext: resourceVcdLBAppRuleDelete,
		Importer: &schema.ResourceImporter{
			StateContext: resourceVcdLBAppRuleImport,
		},

		Schema: map[string]*schema.Schema{
			"org": {
				Type:     schema.TypeString,
				Optional: true,
				ForceNew: true,
				Description: "The name of organization to use, optional if defined at provider " +
					"level. Useful when connected as sysadmin working across different organizations",
			},
			"vdc": {
				Type:        schema.TypeString,
				Optional:    true,
				ForceNew:    true,
				Description: "The name of VDC to use, optional if defined at provider level",
			},
			"edge_gateway": {
				Type:        schema.TypeString,
				Required:    true,
				ForceNew:    true,
				Description: "Edge gateway name in which the LB Application Rule is located",
			},
			"name": {
				Type:        schema.TypeString,
				Required:    true,
				Description: "Unique LB Application Rule name",
			},
			"script": {
				Type:     schema.TypeString,
				Required: true,
				Description: "The script for the application rule. Note - you may find HEREDOC " +
					"useful to pass multiline strings",
			},
		},
	}
}

func resourceVcdLBAppRuleCreate(ctx context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	vcdClient := meta.(*VCDClient)
	vcdClient.lockParentEdgeGtw(d)
	defer vcdClient.unLockParentEdgeGtw(d)

	edgeGateway, err := vcdClient.GetEdgeGatewayFromResource(d, "edge_gateway")
	if err != nil {
		return diag.Errorf(errorUnableToFindEdgeGateway, err)
	}

	LBRule, err := getLBAppRuleType(d)
	if err != nil {
		return diag.Errorf("unable to create load balancer application rule type: %s", err)
	}

	createdPool, err := edgeGateway.CreateLbAppRule(LBRule)
	if err != nil {
		return diag.Errorf("error creating new load balancer application rule: %s", err)
	}

	err = setLBAppRuleData(d, createdPool)
	if err != nil {
		return diag.FromErr(err)
	}
	d.SetId(createdPool.ID)
	return readAfterWrite(ctx, d, meta, resourceVcdLBAppRuleRead, "load balancer application rule")
}

func resourceVcdLBAppRuleRead(_ context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	vcdClient := meta.(*VCDClient)

	edgeGateway, err := vcdClient.GetEdgeGatewayFromResource(d, "edge_gateway")
	if err != nil {
		return diag.Errorf(errorUnableToFindEdgeGateway, err)
	}

	readLBRule, err := edgeGateway.GetLbAppRuleById(d.Id())
	if govcd.ContainsNotFound(err) {
		log.Printf("[INFO] unable to find load balancer application rule with ID %s: %s. Removing from state", d.Id(), err)
		d.SetId("")
		return nil
	}
	if err != nil {
		return diag.Errorf("unable to find load balancer application rule with ID %s: %s", d.Id(), err)
	}

	return diag.FromErr(setLBAppRuleData(d, readLBRule))
}

func resourceVcdLBAppRuleUpdate(_ context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	vcdClient := meta.(*VCDClient)
	vcdClient.lockParentEdgeGtw(d)
	defer vcdClient.unLockParentEdgeGtw(d)

	edgeGateway, err := vcdClient.GetEdgeGatewayFromResource(d, "edge_gateway")
	if err != nil {
		return diag.Errorf(errorUnableToFindEdgeGateway, err)
	}

	updateLBRuleConfig, err := getLBAppRuleType(d)
	if err != nil {
		return diag.Errorf("could not create load balancer application rule type for update: %s", err)
	}
	updateLBRuleConfig.ID = d.Id() // We already know an ID for update and it allows to change name

	updatedLBRule, err := edgeGateway.UpdateLbAppRule(updateLBRuleConfig)
	if err != nil {
		return diag.Errorf("unable to update load balancer application rule with ID %s: %s", d.Id(), err)
	}

	if err := setLBAppRuleData(d, updatedLBRule); err != nil {
		return diag.FromErr(err)
	}

	return nil
}

func resourceVcdLBAppRuleDelete(_ context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	vcdClient := meta.(*VCDClient)
	vcdClient.lockParentEdgeGtw(d)
	defer vcdClient.unLockParentEdgeGtw(d)

	edgeGateway, err := vcdClient.GetEdgeGatewayFromResource(d, "edge_gateway")
	if err != nil {
		return diag.Errorf(errorUnableToFindEdgeGateway, err)
	}

	err = edgeGateway.DeleteLbAppRuleById(d.Id())
	if err != nil {
		return diag.Errorf("error deleting load balancer application rule: %s", err)
	}

	d.SetId("")
	return nil
}

// resourceVcdLBAppRuleImport is responsible for importing the resource.
// The following steps happen as part of import
// 1. The user supplies `terraform import _resource_name_ _the_id_string_` command
// 2. `_the_id_string_` contains a dot formatted path to resource as in the example below
// 3. The functions splits the dot-formatted path and tries to lookup the object
// 4. If the lookup succeeds it sets the ID field for `_resource_name_` resource in statefile
// (the resource must be already defined in .tf config otherwise `terraform import` will complain)
// 5. `terraform refresh` is being implicitly launched. The Read method looks up all other fields
// based on the known ID of object.
//
// Example resource name (_resource_name_): vcd_lb_app_rule.my-test-app-rule
// Example import path (_the_id_string_): org.vdc.edge-gw.existing-app-rule
// Note: the separator can be changed using Provider.import_separator or variable VCD_IMPORT_SEPARATOR
func resourceVcdLBAppRuleImport(_ context.Context, d *schema.ResourceData, meta interface{}) ([]*schema.ResourceData, error) {
	resourceURI := strings.Split(d.Id(), ImportSeparator)
	if len(resourceURI) != 4 {
		return nil, fmt.Errorf("resource name must be specified in such way org.vdc.edge-gw.existing-app-rule")
	}
	orgName, vdcName, edgeName, appRuleName := resourceURI[0], resourceURI[1], resourceURI[2], resourceURI[3]

	vcdClient := meta.(*VCDClient)
	edgeGateway, err := vcdClient.GetEdgeGateway(orgName, vdcName, edgeName)
	if err != nil {
		return nil, fmt.Errorf(errorUnableToFindEdgeGateway, err)
	}

	readLBRule, err := edgeGateway.GetLbAppRuleByName(appRuleName)
	if err != nil {
		return []*schema.ResourceData{}, fmt.Errorf("unable to find load balancer application rule with name %s: %s",
			d.Id(), err)
	}

	dSet(d, "org", orgName)
	dSet(d, "vdc", vdcName)
	dSet(d, "edge_gateway", edgeName)
	dSet(d, "name", appRuleName)

	d.SetId(readLBRule.ID)
	return []*schema.ResourceData{d}, nil
}

// getLBAppRuleType converts Terraform resource data into types.LbAppRule type for API request.
func getLBAppRuleType(d *schema.ResourceData) (*types.LbAppRule, error) {
	lbAppRule := &types.LbAppRule{
		Name:   d.Get("name").(string),
		Script: d.Get("script").(string),
	}

	return lbAppRule, nil
}

// setLBAppRuleData sets name and script API fields. API output returns a single string terminated
// by newline ("\n") for each line of script. If a user wants to set multiline script Terraform's
// HEREDOC syntax is helpful.
// This terraform configuration
// script = <<-EOT
//
//	acl vmware_page url_beg / vmware redirect location https://www.vmware.com/ ifvmware_page
//	acl other_page2 url_beg / other2 redirect location https://www.other2.com/ ifother_page2
//	acl hello payload(0,6) -m bin 48656c6c6f0a
//	EOT
//
// is rendered as such API call
// <script>acl en req.fhdr(accept-language),language(es;fr;en) -m str en\nuse_backend english if en</script>
func setLBAppRuleData(d *schema.ResourceData, LBRule *types.LbAppRule) error {
	dSet(d, "script", LBRule.Script)
	dSet(d, "name", LBRule.Name)
	return nil
}
