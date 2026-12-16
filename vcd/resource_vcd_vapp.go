package vcd

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/vmware/go-vcloud-director/v2/govcd"
)

const vAppUnknownStatus = "-unknown-status-"

func resourceVcdVApp() *schema.Resource {
	return &schema.Resource{
		CreateContext: resourceVcdVAppCreate,
		UpdateContext: resourceVcdVAppUpdate,
		ReadContext:   resourceVcdVAppRead,
		DeleteContext: resourceVcdVAppDelete,
		Importer: &schema.ResourceImporter{
			StateContext: resourceVcdVappImport,
		},

		Schema: map[string]*schema.Schema{
			"name": {
				Type:        schema.TypeString,
				Required:    true,
				ForceNew:    true,
				Description: "A name for the vApp, unique withing the VDC",
			},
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
			"description": {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Optional description of the vApp",
			},
			"metadata": {
				Type:          schema.TypeMap,
				Optional:      true,
				Computed:      true, // To be compatible with `metadata_entry`
				Description:   "Key value map of metadata to assign to this vApp. Key and value can be any string.",
				Deprecated:    "Use metadata_entry instead",
				ConflictsWith: []string{"metadata_entry"},
			},
			"metadata_entry": metadataEntryResourceSchemaDeprecated("vApp"),
			"href": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "vApp Hyper Reference",
			},
			"power_on": {
				Type:        schema.TypeBool,
				Optional:    true,
				Default:     false,
				Description: "A boolean value stating if this vApp should be powered on",
			},
			"guest_properties": {
				Type:        schema.TypeMap,
				Optional:    true,
				Description: "Key/value settings for guest properties. Will be picked up by new VMs when created.",
			},
			"status": {
				Type:        schema.TypeInt,
				Computed:    true,
				Description: "Shows the status code of the vApp",
			},
			"status_text": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "Shows the status of the vApp",
			},
			"vm_names": {
				Type:        schema.TypeList,
				Computed:    true,
				Description: "List of VMs in this vApp",
				Elem:        &schema.Schema{Type: schema.TypeString},
			},
			"vapp_network_names": {
				Type:        schema.TypeList,
				Computed:    true,
				Description: "List of vApp networks connected to this vApp",
				Elem:        &schema.Schema{Type: schema.TypeString},
			},
			"vapp_org_network_names": {
				Type:        schema.TypeList,
				Computed:    true,
				Description: "List of vApp Org networks connected to this vApp",
				Elem:        &schema.Schema{Type: schema.TypeString},
			},
			"lease": {
				Type:        schema.TypeList,
				Optional:    true,
				Computed:    true,
				MaxItems:    1,
				Description: "Defines lease parameters for this vApp",
				Elem: &schema.Resource{
					Schema: map[string]*schema.Schema{
						"runtime_lease_in_sec": {
							Type:         schema.TypeInt,
							Required:     true,
							Description:  "How long any of the VMs in the vApp can run before the vApp is automatically powered off or suspended. 0 means never expires",
							ValidateFunc: validateIntLeaseSeconds(), // Lease can be either 0 or 3600+
						},
						"storage_lease_in_sec": {
							Type:         schema.TypeInt,
							Required:     true,
							Description:  "How long the vApp is available before being automatically deleted or marked as expired. 0 means never expires",
							ValidateFunc: validateIntLeaseSeconds(), // Lease can be either 0 or 3600+
						},
					},
				},
			},
			"inherited_metadata": {
				Type:        schema.TypeMap,
				Computed:    true,
				Description: "A map that contains metadata that is automatically added by VCD (10.5.1+) and provides details on the origin of the vApp",
			},
		},
	}
}

func resourceVcdVAppCreate(ctx context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	vcdClient := meta.(*VCDClient)
	_, vdc, err := vcdClient.GetOrgAndVdcFromResource(d)
	if err != nil {
		return diag.Errorf("error retrieving Org and VDC: %s", err)
	}

	vappName := d.Get("name").(string)
	vappDescription := d.Get("description").(string)
	vcdClient.lockVapp(d)
	defer vcdClient.unLockVapp(d)

	vapp, err := vdc.CreateRawVApp(vappName, vappDescription)
	if err != nil {
		return diag.Errorf("error creating vApp %s: %s", vappName, err)
	}

	if _, ok := d.GetOk("guest_properties"); ok {

		// Even though vApp has a task and waits for its completion it happens that it is not ready
		// for operation just after provisioning therefore we wait for it to exit UNRESOLVED state
		err = vapp.BlockWhileStatus("UNRESOLVED", vcdClient.MaxRetryTimeout)
		if err != nil {
			return diag.Errorf("timed out waiting for vApp to exit UNRESOLVED state: %s", err)
		}

		guestProperties, err := getGuestProperties(d)
		if err != nil {
			return diag.Errorf("unable to convert guest properties to data structure")
		}

		log.Printf("[TRACE] Setting vApp guest properties")
		_, err = vapp.SetProductSectionList(guestProperties)
		if err != nil {
			return diag.Errorf("error setting guest properties: %s", err)
		}
	}

	d.SetId(vapp.VApp.ID)

	return resourceVcdVAppUpdate(ctx, d, meta)
}

func resourceVcdVAppUpdate(ctx context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	vcdClient := meta.(*VCDClient)

	org, vdc, err := vcdClient.GetOrgAndVdcFromResource(d)
	if err != nil {
		return diag.Errorf(errorRetrievingOrgAndVdc, err)
	}

	vapp, err := vdc.GetVAppByNameOrId(d.Id(), false)

	if err != nil {
		return diag.Errorf("error finding VApp: %s", err)
	}

	var runtimeLease = vapp.VApp.LeaseSettingsSection.DeploymentLeaseInSeconds
	var storageLease = vapp.VApp.LeaseSettingsSection.StorageLeaseInSeconds
	rawLeaseSection1, ok := d.GetOk("lease")
	if ok {
		// We have a lease block
		rawLeaseSection2 := rawLeaseSection1.([]interface{})
		leaseSection := rawLeaseSection2[0].(map[string]interface{})
		runtimeLease = leaseSection["runtime_lease_in_sec"].(int)
		storageLease = leaseSection["storage_lease_in_sec"].(int)
	} else {
		// No lease block: we read the lease defaults from the Org
		adminOrg, err := vcdClient.GetAdminOrgById(org.Org.ID)
		if err != nil {
			return diag.Errorf("error retrieving admin Org from parent Org in vApp %s: %s", vapp.VApp.Name, err)
		}
		if adminOrg.AdminOrg.OrgSettings == nil || adminOrg.AdminOrg.OrgSettings.OrgVAppLeaseSettings == nil {
			return diag.Errorf("error retrieving Org lease settings")
		}
		runtimeLease = *adminOrg.AdminOrg.OrgSettings.OrgVAppLeaseSettings.DeploymentLeaseSeconds
		storageLease = *adminOrg.AdminOrg.OrgSettings.OrgVAppLeaseSettings.StorageLeaseSeconds
	}

	if runtimeLease != vapp.VApp.LeaseSettingsSection.DeploymentLeaseInSeconds ||
		storageLease != vapp.VApp.LeaseSettingsSection.StorageLeaseInSeconds {
		err = vapp.RenewLease(runtimeLease, storageLease)
		if err != nil {
			return diag.Errorf("error updating VApp lease terms: %s", err)
		}
	}
	if d.HasChange("description") {
		err = vapp.UpdateNameDescription(d.Get("name").(string), d.Get("description").(string))
		if err != nil {
			return diag.Errorf("error updating VApp: %s", err)
		}
	}
	if d.HasChange("guest_properties") {
		vappProperties, err := getGuestProperties(d)
		if err != nil {
			return diag.Errorf("unable to convert guest properties to data structure")
		}

		log.Printf("[TRACE] Updating vApp guest properties")
		_, err = vapp.SetProductSectionList(vappProperties)
		if err != nil {
			return diag.Errorf("error setting guest properties: %s", err)
		}
	}

	err = createOrUpdateMetadata(d, vapp, "metadata")
	if err != nil {
		return diag.FromErr(err)
	}

	if d.HasChange("power_on") {
		shouldBePoweredOn := d.Get("power_on").(bool)
		shouldBePoweredOff := !shouldBePoweredOn
		if shouldBePoweredOn {
			task, err := vapp.PowerOn()
			if err != nil {
				return diag.Errorf("error Powering On: %s", err)
			}
			err = task.WaitTaskCompletion()
			if err != nil {
				return diag.Errorf("error completing tasks: %s", err)
			}
		}

		if shouldBePoweredOff {
			task, err := vapp.Undeploy() // UI Button "Power Off" calls undeploy API endpoint
			if err != nil {
				return diag.Errorf("error Powering Off: %s", err)
			}
			err = task.WaitTaskCompletion()
			if err != nil {
				return diag.Errorf("error completing tasks: %s", err)
			}
		}
	}

	return resourceVcdVAppRead(ctx, d, meta)
}

func resourceVcdVAppRead(_ context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	return genericVcdVAppRead(d, meta, "resource")
}

func genericVcdVAppRead(d *schema.ResourceData, meta interface{}, origin string) diag.Diagnostics {
	var diags diag.Diagnostics
	vcdClient := meta.(*VCDClient)

	_, vdc, err := vcdClient.GetOrgAndVdcFromResource(d)
	if err != nil {
		return diag.Errorf(errorRetrievingOrgAndVdc, err)
	}
	identifier := d.Id()

	if identifier == "" {
		identifier = d.Get("name").(string)
	}
	if identifier == "" {
		return diag.Errorf("[vapp read] no identifier provided")
	}
	vapp, err := vdc.GetVAppByNameOrId(identifier, false)
	if err != nil {
		// Only remove the vApp from state when it is confirmed to be gone. Any other error (e.g. a 503
		// from VCD) must be returned, otherwise an existing vApp would be dropped from state
		if origin == "resource" && govcd.ContainsNotFound(err) {
			log.Printf("[DEBUG] Unable to find vApp. Removing from tfstate")
			d.SetId("")
			return nil
		}
		return diag.Errorf("[vapp read] error retrieving vApp %s: %s", identifier, err)
	}

	// update guest properties
	guestProperties, err := vapp.GetProductSectionList()
	if err != nil {
		return diag.Errorf("unable to read guest properties: %s", err)
	}

	err = setGuestProperties(d, guestProperties)
	if err != nil {
		return diag.Errorf("unable to set guest properties in state: %s", err)
	}

	leaseInfo, err := vapp.GetLease()
	if err != nil {
		return diag.Errorf("unable to get lease information: %s", err)
	}
	leaseData := []map[string]interface{}{
		{
			"runtime_lease_in_sec": leaseInfo.DeploymentLeaseInSeconds,
			"storage_lease_in_sec": leaseInfo.StorageLeaseInSeconds,
		},
	}
	err = d.Set("lease", leaseData)
	if err != nil {
		return diag.Errorf("unable to set lease information in state: %s", err)
	}
	var vmNames []string
	if vapp.VApp.Children != nil {
		for _, vm := range vapp.VApp.Children.VM {
			vmNames = append(vmNames, vm.Name)
		}
		sort.Strings(vmNames)
	}
	err = d.Set("vm_names", vmNames)
	if err != nil {
		return diag.Errorf("error setting VM names for vApp %s: %s", vapp.VApp.Name, err)
	}
	var vappNetworkNames []string
	var vappOrgNetworkNames []string
	vappNetworks, err := vapp.QueryVappNetworks(nil)
	if err != nil {
		return diag.Errorf("error querying vApp networks for vApp %s: %s", vapp.VApp.Name, err)
	}
	if len(vappNetworks) > 0 {
		for _, net := range vappNetworks {
			vappNetworkNames = append(vappNetworkNames, net.Name)
		}
		sort.Strings(vappNetworkNames)
	}
	err = d.Set("vapp_network_names", vappNetworkNames)
	if err != nil {
		return diag.Errorf("error setting vApp network names for vApp %s: %s", vapp.VApp.Name, err)
	}
	vappOrgNetworks, err := vapp.QueryVappOrgNetworks(nil)
	if err != nil {
		return diag.Errorf("error querying vApp Org networks for vApp %s: %s", vapp.VApp.Name, err)
	}
	if len(vappOrgNetworks) > 0 {
		for _, net := range vappOrgNetworks {
			vappOrgNetworkNames = append(vappOrgNetworkNames, net.Name)
		}
		sort.Strings(vappOrgNetworkNames)
	}
	err = d.Set("vapp_org_network_names", vappOrgNetworkNames)
	if err != nil {
		return diag.Errorf("error setting vApp Org network names for vApp %s: %s", vapp.VApp.Name, err)
	}
	statusText, err := vapp.GetStatus()
	if err != nil {
		statusText = vAppUnknownStatus
	}
	dSet(d, "status", vapp.VApp.Status)
	dSet(d, "status_text", statusText)
	dSet(d, "href", vapp.VApp.HREF)
	dSet(d, "description", vapp.VApp.Description)
	d.SetId(vapp.VApp.ID)

	diags = append(diags, updateMetadataInStateDeprecated(d, vcdClient, "vcd_vapp", vapp)...)
	if diags != nil && diags.HasError() {
		return diags
	}

	// This must be checked at the end as updateMetadataInStateDeprecated can throw Warning diagnostics
	if len(diags) > 0 {
		return diags
	}
	return nil
}

func resourceVcdVAppDelete(_ context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	vcdClient := meta.(*VCDClient)

	vcdClient.lockVapp(d)
	defer vcdClient.unLockVapp(d)

	_, vdc, err := vcdClient.GetOrgAndVdcFromResource(d)
	if err != nil {
		return diag.Errorf(errorRetrievingOrgAndVdc, err)
	}

	vapp, err := vdc.GetVAppByNameOrId(d.Id(), false)
	if err != nil {
		return diag.Errorf("error finding vapp: %s", err)
	}

	// to avoid network destroy issues - detach networks from vApp
	task, err := vapp.RemoveAllNetworks()
	if err != nil {
		return diag.Errorf("error with networking change: %#v", err)
	}
	err = task.WaitTaskCompletion()
	if err != nil {
		return diag.Errorf("error changing network: %#v", err)
	}

	err = tryUndeploy(*vapp)
	if err != nil {
		return diag.FromErr(err)
	}

	task, err = vapp.Delete()
	if err != nil {
		return diag.Errorf("error deleting: %#v", err)
	}

	err = task.WaitTaskCompletion()
	if err != nil {
		return diag.Errorf("error with deleting vApp task: %#v", err)
	}

	return nil
}

// Try to undeploy a vApp, but do not throw an error if the vApp is powered off.
// Very often the vApp is powered off at this point and Undeploy() would fail with error:
// "The requested operation could not be executed since vApp vApp_name is not running"
// So, if the error matches we just ignore it and the caller may fast forward to vapp.Delete()
func tryUndeploy(vapp govcd.VApp) error {
	task, err := vapp.Undeploy()
	var reErr = regexp.MustCompile(`.*The requested operation could not be executed since vApp.*is not running.*`)
	if err != nil && reErr.MatchString(err.Error()) {
		// ignore - can't be undeployed
		return nil
	} else if err != nil {
		return fmt.Errorf("error undeploying vApp: %#v", err)
	}

	err = task.WaitTaskCompletion()
	if err != nil {
		return fmt.Errorf("error undeploying vApp: %#v", err)
	}
	return nil
}

// resourceVcdVappImport is responsible for importing the resource.
// The following steps happen as part of import
// 1. The user supplies `terraform import _resource_name_ _the_id_string_` command
// 2. `_the_id_string_` contains a dot formatted path to resource as in the example below
// 3. The functions splits the dot-formatted path and tries to lookup the object
// 4. If the lookup succeeds it sets the ID field for `_resource_name_` resource in statefile
// (the resource must be already defined in .tf config otherwise `terraform import` will complain)
// 5. `terraform refresh` is being implicitly launched. The Read method looks up all other fields
// based on the known ID of object.
//
// Example resource name (_resource_name_): vcd_vapp.vapp_name
// Example import path (_the_id_string_): org-name.vdc-name.vapp-name
func resourceVcdVappImport(_ context.Context, d *schema.ResourceData, meta interface{}) ([]*schema.ResourceData, error) {
	resourceURI := strings.Split(d.Id(), ImportSeparator)
	if len(resourceURI) != 3 {
		return nil, fmt.Errorf("[vapp import] resource name must be specified as org-name.vdc-name.vapp-name")
	}
	orgName, vdcName, vappName := resourceURI[0], resourceURI[1], resourceURI[2]

	vcdClient := meta.(*VCDClient)
	_, vdc, err := vcdClient.GetOrgAndVdc(orgName, vdcName)
	if err != nil {
		return nil, fmt.Errorf("[vapp import] unable to find VDC %s: %s ", vdcName, err)
	}

	vapp, err := vdc.GetVAppByName(vappName, false)
	if err != nil {
		return nil, fmt.Errorf("[vapp import] error retrieving vapp %s: %s", vappName, err)
	}
	dSet(d, "name", vappName)
	dSet(d, "org", orgName)
	dSet(d, "vdc", vdcName)
	d.SetId(vapp.VApp.ID)
	return []*schema.ResourceData{d}, nil
}
