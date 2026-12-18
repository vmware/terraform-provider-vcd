package vcd

//lint:file-ignore SA1019 ignore deprecated functions
import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/validation"
	"github.com/kr/pretty"
	"github.com/vmware/go-vcloud-director/v2/govcd"
	"github.com/vmware/go-vcloud-director/v2/types/v56"
	"github.com/vmware/go-vcloud-director/v2/util"
)

type typeOfVm string

const (
	standaloneVmType typeOfVm = "vcd_vm"
	vappVmType       typeOfVm = "vcd_vapp_vm"
)

// vmImageSource defines if the VM source image is a catalog template or an existing VM
type vmImageSource string

const (
	vmSourceCatalogTemplate vmImageSource = "catalog_template"
	vmSourceVmCopy          vmImageSource = "vm_copy"
)

// Maintenance guide for VM code
//
// VM codebase grew to be quite complicated because of a few reasons:
// * It is a resource with many API quirks
// * There are 4 different go-vcloud-director SDK types for creating VM
//   * `types.InstantiateVmTemplateParams` (Standalone VM from template or VM Copy from another VM)
//   * `types.ReComposeVAppParams` (vApp VM from template or VM Copy from another VM)
//   * `types.RecomposeVAppParamsForEmptyVm` (Empty vApp VM)
//   * `types.CreateVmParams` (Empty Standalone VM)
// They also use different functions. All VM types are directly populated in resource code instead of
// pre-creating functions in go-vcloud-director SDK. This is done because we had to constantly change
// parent SDK functions and add a new field just because there is a new feature - be it storage
// profile, compute policy, or something else.
//
// The best chance to avoid breaking feature parity between all 4 types is to create them with minimal
// configuration and then perform additional updates in a code that is shared between all 4 types.
// Some features though must go into VM definition during creation (for example storage profile,
// CPU/RAM/sizing policy configuration)
//
//
// CPU/Memory management. CPU and Memory settings can come from 3 different places:
// * `memory` and `cpu` fields in resource definition
// * from specified sizing policy
// * inherited from template (only for template based VMs)
//
// There are quite a few `vm.Refresh` operations being run in creation code. This is done because
// some explicit endpoint API calls still change the main VM structure. Calling multiple different
// functions in a row poses a risk of re-applying older VM structure with subsequent calls.
// Time cost of `vm.Refresh` was measured to be from ~0.5s up to ~1.2s per call depending on client
// latency.
//
// Important notes.
// * Whenever calling VM update functions, be sure that VM is refreshed after applying them as the
// next function call may reset the value to old one as VM does not have flexible structure and
// often changing the name requires "reconfigure" operation.

func resourceVcdVAppVm() *schema.Resource {
	return &schema.Resource{
		CreateContext: resourceVcdVAppVmCreate,
		UpdateContext: resourceVcdVAppVmUpdate,
		ReadContext:   resourceVcdVAppVmRead,
		DeleteContext: resourceVcdVAppVmDelete,
		Importer: &schema.ResourceImporter{
			StateContext: resourceVcdVappVmImport,
		},
		Schema: vmSchemaFunc(vappVmType),
	}
}

// VM Schema is defined as global so that it can be directly accessible in other places
func vmSchemaFunc(vmType typeOfVm) map[string]*schema.Schema {
	return map[string]*schema.Schema{
		"vapp_name": {
			Type:        schema.TypeString,
			Required:    vmType == vappVmType,
			Optional:    vmType == standaloneVmType,
			Computed:    vmType == standaloneVmType,
			ForceNew:    vmType == vappVmType,
			Description: "The vApp this VM belongs to - Required, unless it is a standalone VM",
		},
		"vapp_id": {
			Type:        schema.TypeString,
			Computed:    true,
			Description: "ID of parent vApp",
		},
		"vm_type": {
			Type:        schema.TypeString,
			Computed:    true,
			Description: fmt.Sprintf("Type of VM: either '%s' or '%s'", vappVmType, standaloneVmType),
		},
		"name": {
			Type:        schema.TypeString,
			Required:    true,
			ForceNew:    true,
			Description: "A name for the VM, unique within the vApp",
		},
		"computer_name": {
			Type:        schema.TypeString,
			Optional:    true,
			Computed:    true,
			Description: "Computer name to assign to this virtual machine",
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
		"template_name": {
			Type:             schema.TypeString,
			Optional:         true,
			ForceNew:         true,
			Deprecated:       "Use `vapp_template_id` instead",
			Description:      "The name of the vApp Template to use",
			ConflictsWith:    []string{"vapp_template_id"},
			DiffSuppressFunc: suppressTextAfterImport(),
		},
		"vapp_template_id": {
			Type:             schema.TypeString,
			Optional:         true,
			ForceNew:         true,
			Description:      "The URN of the vApp Template to use",
			ConflictsWith:    []string{"template_name", "catalog_name"},
			DiffSuppressFunc: suppressTextAfterImport(),
		},
		"vm_name_in_template": {
			Type:        schema.TypeString,
			Optional:    true,
			ForceNew:    true,
			Description: "The name of the VM in vApp Template to use. In cases when vApp template has more than one VM",
		},
		"catalog_name": {
			Type:             schema.TypeString,
			Optional:         true,
			Deprecated:       "You should use `vapp_template_id` or `boot_image_id` without the need of a catalog name",
			Description:      "The catalog name in which to find the given vApp Template or media for boot_image",
			ConflictsWith:    []string{"vapp_template_id", "boot_image_id"},
			DiffSuppressFunc: suppressTextAfterImport(),
		},
		"copy_from_vm_id": {
			Type:          schema.TypeString,
			Optional:      true,
			ForceNew:      true,
			Description:   "Source VM that should be copied from",
			ConflictsWith: []string{"template_name", "vapp_template_id", "catalog_name"},
		},
		"description": {
			Type:        schema.TypeString,
			Optional:    true,
			Computed:    true,
			Description: "The VM description",
		},
		"memory": {
			Type:         schema.TypeInt,
			Optional:     true,
			Computed:     true,
			Description:  "The amount of RAM (in MB) to allocate to the VM",
			ValidateFunc: validateMultipleOf4(),
		},
		"memory_reservation": {
			Type:        schema.TypeInt,
			Optional:    true,
			Computed:    true,
			Description: "The amount of RAM (in MB) reservation on the underlying virtualization infrastructure",
		},
		"memory_priority": {
			Type:         schema.TypeString,
			Optional:     true,
			Computed:     true,
			Description:  "Pre-determined relative priorities according to which the non-reserved portion of this resource is made available to the virtualized workload",
			ValidateFunc: validation.StringInSlice([]string{"LOW", "NORMAL", "HIGH", "CUSTOM"}, false),
		},
		"memory_shares": {
			Type:        schema.TypeInt,
			Optional:    true,
			Computed:    true,
			Description: "Custom priority for the resource. This is a read-only, unless the `memory_priority` is CUSTOM",
		},
		"memory_limit": {
			Type:        schema.TypeInt,
			Optional:    true,
			Computed:    true,
			Description: "The limit for how much of memory can be consumed on the underlying virtualization infrastructure. This is only valid when the resource allocation is not unlimited.",
		},
		"cpus": {
			Type:        schema.TypeInt,
			Optional:    true,
			Computed:    true,
			Description: "The number of virtual CPUs to allocate to the VM",
		},
		"cpu_cores": {
			Type:        schema.TypeInt,
			Optional:    true,
			Computed:    true,
			Description: "The number of cores per socket",
		},
		"cpu_reservation": {
			Type:        schema.TypeInt,
			Optional:    true,
			Computed:    true,
			Description: "The amount of MHz reservation on the underlying virtualization infrastructure",
		},
		"cpu_priority": {
			Type:         schema.TypeString,
			Optional:     true,
			Computed:     true,
			Description:  "Pre-determined relative priorities according to which the non-reserved portion of this resource is made available to the virtualized workload",
			ValidateFunc: validation.StringInSlice([]string{"LOW", "NORMAL", "HIGH", "CUSTOM"}, false),
		},
		"cpu_shares": {
			Type:        schema.TypeInt,
			Optional:    true,
			Computed:    true,
			Description: "Custom priority for the resource. This is a read-only, unless the `cpu_priority` is CUSTOM",
		},
		"cpu_limit": {
			Type:        schema.TypeInt,
			Optional:    true,
			Computed:    true,
			Description: "The limit for how much of CPU can be consumed on the underlying virtualization infrastructure. This is only valid when the resource allocation is not unlimited.",
		},
		"metadata": {
			Type:          schema.TypeMap,
			Optional:      true,
			Computed:      true, // To be compatible with `metadata_entry`
			Description:   "Key value map of metadata to assign to this VM",
			Deprecated:    "Use metadata_entry instead",
			ConflictsWith: []string{"metadata_entry"},
		},
		"metadata_entry": metadataEntryResourceSchemaDeprecated("VM"),
		"href": {
			Type:        schema.TypeString,
			Optional:    true,
			Computed:    true,
			Description: "VM Hyper Reference",
		},
		"accept_all_eulas": {
			Type:             schema.TypeBool,
			Optional:         true,
			Default:          true,
			Description:      "Automatically accept EULA if OVA has it",
			DiffSuppressFunc: suppressFieldAfterImport("accept_all_eulas"),
		},
		"power_on": {
			Type:             schema.TypeBool,
			Optional:         true,
			Default:          true,
			Description:      "A boolean value stating if this VM should be powered on",
			DiffSuppressFunc: suppressFieldAfterImport("power_on"),
		},
		"storage_profile": {
			Type:        schema.TypeString,
			Optional:    true,
			Computed:    true,
			Description: "Storage profile to override the default one",
		},
		"os_type": {
			Type:        schema.TypeString,
			Optional:    true,
			Computed:    true,
			Description: "Operating System type. Possible values can be found in documentation.",
		},
		"firmware": {
			Type:         schema.TypeString,
			Optional:     true,
			Computed:     true,
			ValidateFunc: validation.StringInSlice([]string{"efi", "bios"}, false),
			Description: "Firmware of the VM. Can be either EFI or BIOS, availability" +
				"depending on the os_type argument. If unset, is set to 'bios' by default. Changing the value when `power_on` is set to true, will cause a reboot of the VM.",
		},
		"hardware_version": {
			Type:        schema.TypeString,
			Optional:    true,
			Computed:    true,
			Description: "Virtual Hardware Version (e.g.`vmx-14`, `vmx-13`, `vmx-12`, etc.)",
		},
		"boot_image": {
			Type:          schema.TypeString,
			Optional:      true,
			Deprecated:    "Use `boot_image_id` instead",
			Description:   "Media name to add as boot image.",
			ConflictsWith: []string{"boot_image_id"},
		},
		"boot_image_id": {
			Type:          schema.TypeString,
			Optional:      true,
			Description:   "The URN of the media to use as boot image.",
			ConflictsWith: []string{"boot_image", "catalog_name"},
		},
		"network_dhcp_wait_seconds": {
			Optional:     true,
			Type:         schema.TypeInt,
			ValidateFunc: validation.IntAtLeast(0),
			Description: "Optional number of seconds to try and wait for DHCP IP (valid for " +
				"'network' block only)",
		},
		"network": {
			Optional:    true,
			Type:        schema.TypeList,
			Description: " A block to define network interface. Multiple can be used.",
			Elem: &schema.Resource{
				Schema: map[string]*schema.Schema{
					"type": {
						Required:     true,
						Type:         schema.TypeString,
						ValidateFunc: vmNetworkTypeValidator(vmType),
						Description:  "Network type to use: 'vapp', 'org' or 'none'. Use 'vapp' for vApp network, 'org' to attach Org VDC network. 'none' for empty NIC.",
					},
					"ip_allocation_mode": {
						Required:     true,
						Type:         schema.TypeString,
						ValidateFunc: validation.StringInSlice([]string{"POOL", "DHCP", "MANUAL", "NONE"}, false),
						Description:  "IP address allocation mode. One of POOL, DHCP, MANUAL, NONE",
					},
					"name": {
						ForceNew:    false,
						Optional:    true, // In case of type = none it is not required
						Type:        schema.TypeString,
						Description: "Name of the network this VM should connect to. Always required except for `type` `NONE`",
					},
					"ip": {
						Computed:     true,
						Optional:     true,
						Type:         schema.TypeString,
						ValidateFunc: checkEmptyOrSingleIP(), // Must accept empty string to ease using HCL interpolation
						Description:  "IP of the VM. Settings depend on `ip_allocation_mode`. Omitted or empty for DHCP, POOL, NONE. Required for MANUAL",
					},
					"is_primary": {
						Optional: true,
						Computed: true,
						// By default, if the value is omitted it will report schema change
						// on every terraform operation. The below function
						// suppresses such cases "" => "false" when applying.
						DiffSuppressFunc: falseBoolSuppress(),
						Type:             schema.TypeBool,
						Description:      "Set to true if network interface should be primary. First network card in the list will be primary by default",
					},
					"mac": {
						Computed:    true,
						Optional:    true,
						Type:        schema.TypeString,
						Description: "Mac address of network interface",
					},
					"adapter_type": {
						Type:             schema.TypeString,
						Computed:         true,
						Optional:         true,
						DiffSuppressFunc: suppressCase,
						Description:      "Network card adapter type. (e.g. 'E1000', 'E1000E', 'SRIOVETHERNETCARD', 'VMXNET3', 'PCNet32')",
					},
					"connected": {
						Type:        schema.TypeBool,
						Optional:    true,
						Default:     true,
						Description: "It defines if NIC is connected or not.",
					},
					"secondary_ip_allocation_mode": {
						Computed:     true, //  Allocation mode is NONE by default
						Optional:     true,
						Type:         schema.TypeString,
						ValidateFunc: validation.StringInSlice([]string{"POOL", "DHCP", "MANUAL", "NONE"}, false),
						Description:  "Secondary (IPv6) IP address allocation mode. One of POOL, DHCP, MANUAL, NONE",
					},
					"secondary_ip": {
						Computed:     true,
						Optional:     true,
						Type:         schema.TypeString,
						ValidateFunc: checkEmptyOrSingleIP(), // Must accept empty string to ease using HCL interpolation
						Description:  "Secondary (IPv6) IP of the VM. Settings depend on `secondary_ip_allocation_mode`. Omitted or empty for DHCP, POOL, NONE. Required for MANUAL",
					},
				},
			},
		},
		"disk": {
			Type: schema.TypeSet,
			Elem: &schema.Resource{Schema: map[string]*schema.Schema{
				"name": {
					Type:        schema.TypeString,
					Required:    true,
					Description: "Independent disk name",
				},
				"bus_number": {
					Type:        schema.TypeString,
					Required:    true,
					Description: "Bus number on which to place the disk controller",
				},
				"unit_number": {
					Type:        schema.TypeString,
					Required:    true,
					Description: "Unit number (slot) on the bus specified by BusNumber",
				},
				"size_in_mb": {
					Type:        schema.TypeInt,
					Computed:    true,
					Description: "The size of the disk in MB.",
				},
			}},
			Optional: true,
			Set:      resourceVcdVmIndependentDiskHash,
		},
		"consolidate_disks_on_create": {
			Type:             schema.TypeBool,
			Optional:         true,
			Default:          false,
			ForceNew:         true,
			Description:      "Consolidates disks during creation and allows to change disk size using 'override_template_disk' in fast provisioned VDCs",
			DiffSuppressFunc: suppressFieldAfterImport("consolidate_disks_on_create"),
		},
		"override_template_disk": {
			Type:        schema.TypeSet,
			Optional:    true,
			ForceNew:    true,
			Description: "A block to match internal_disk interface in template. Multiple can be used. Disk will be matched by bus_type, bus_number and unit_number.",
			Elem: &schema.Resource{Schema: map[string]*schema.Schema{
				"bus_type": {
					Type:         schema.TypeString,
					Required:     true,
					ForceNew:     true,
					ValidateFunc: validation.StringInSlice([]string{"ide", "parallel", "sas", "paravirtual", "sata", "nvme"}, false),
					Description:  "The type of disk controller. Possible values: ide, parallel( LSI Logic Parallel SCSI), sas(LSI Logic SAS (SCSI)), paravirtual(Paravirtual (SCSI)), sata, nvme",
				},
				"size_in_mb": {
					Type:        schema.TypeInt,
					ForceNew:    true,
					Required:    true,
					Description: "The size of the disk in MB.",
				},
				"bus_number": {
					Type:        schema.TypeInt,
					ForceNew:    true,
					Required:    true,
					Description: "The number of the SCSI or IDE controller itself.",
				},
				"unit_number": {
					Type:        schema.TypeInt,
					ForceNew:    true,
					Required:    true,
					Description: "The device number on the SCSI or IDE controller of the disk.",
				},
				"iops": {
					Type:        schema.TypeInt,
					ForceNew:    true,
					Optional:    true,
					Description: "Specifies the IOPS for the disk. Default is 0.",
				},
				"storage_profile": {
					Type:        schema.TypeString,
					ForceNew:    true,
					Optional:    true,
					Description: "Storage profile to override the VM default one",
				},
			}},
		},
		"internal_disk": {
			Type:        schema.TypeList,
			Computed:    true,
			Description: "A block will show internal disk details",
			Elem: &schema.Resource{Schema: map[string]*schema.Schema{
				"disk_id": {
					Type:        schema.TypeString,
					Computed:    true,
					Description: "The disk ID.",
				},
				"bus_type": {
					Type:        schema.TypeString,
					Computed:    true,
					Description: "The type of disk controller. Possible values: ide, parallel( LSI Logic Parallel SCSI), sas(LSI Logic SAS (SCSI)), paravirtual(Paravirtual (SCSI)), sata, nvme",
				},
				"size_in_mb": {
					Type:        schema.TypeInt,
					Computed:    true,
					Description: "The size of the disk in MB.",
				},
				"bus_number": {
					Type:        schema.TypeInt,
					Computed:    true,
					Description: "The number of the SCSI or IDE controller itself.",
				},
				"unit_number": {
					Type:        schema.TypeInt,
					Computed:    true,
					Description: "The device number on the SCSI or IDE controller of the disk.",
				},
				"thin_provisioned": {
					Type:        schema.TypeBool,
					Computed:    true,
					Description: "Specifies whether the disk storage is pre-allocated or allocated on demand.",
				},
				"iops": {
					Type:        schema.TypeInt,
					Computed:    true,
					Description: "Specifies the IOPS for the disk. Default is 0.",
				},
				"storage_profile": {
					Type:        schema.TypeString,
					Computed:    true,
					Description: "Storage profile to override the VM default one",
				},
			}},
		},
		"boot_options": {
			Type:        schema.TypeList,
			MinItems:    1,
			MaxItems:    1,
			Optional:    true,
			Computed:    true,
			Description: "A block defining the boot options of a VM",
			Elem: &schema.Resource{Schema: map[string]*schema.Schema{
				"boot_delay": {
					Type:         schema.TypeInt,
					Optional:     true,
					Computed:     true,
					Description:  "Number of milliseconds to wait between powering-on and booting the VM",
					ValidateFunc: validation.IntBetween(0, 10000),
				},
				"boot_retry_delay": {
					Type:         schema.TypeInt,
					Optional:     true,
					Computed:     true,
					Description:  "Delay in milliseconds before a boot retry. Only works if 'boot_retry_enabled' is set to true.",
					ValidateFunc: validation.IntAtLeast(0),
				},
				"boot_retry_enabled": {
					Type:        schema.TypeBool,
					Optional:    true,
					Computed:    true,
					Description: "If set to true, a VM that fails to boot will try again after the 'boot_retry_delay' time period has expired",
				},
				"efi_secure_boot": {
					Type:        schema.TypeBool,
					Optional:    true,
					Computed:    true,
					Description: "If set to true, enables EFI Secure Boot for the VM. Can only be changed when the VM is powered off.",
				},
				"enter_bios_setup_on_next_boot": {
					Type:     schema.TypeBool,
					Optional: true,
					Description: "If set to true, the VM will enter BIOS setup on next boot. " +
						"If a VM is powered on, the field will be set to `false` by VCD and Terraform will return a non-empty plan",
				},
			},
			},
		},
		"expose_hardware_virtualization": {
			Type:        schema.TypeBool,
			Optional:    true,
			Default:     false,
			Description: "Expose hardware-assisted CPU virtualization to guest OS.",
		},
		"guest_properties": {
			Type:        schema.TypeMap,
			Optional:    true,
			Description: "Key/value settings for guest properties",
		},
		"customization": {
			Optional:    true,
			Computed:    true,
			MinItems:    1,
			MaxItems:    1,
			Type:        schema.TypeList,
			Description: "Guest customization block",
			Elem: &schema.Resource{
				Schema: map[string]*schema.Schema{
					"force": {
						ValidateFunc: noopValueWarningValidator(true,
							"Using 'true' value for field 'vcd_vapp_vm.customization.force' will reboot VM on every 'terraform apply' operation"),
						Type:     schema.TypeBool,
						Optional: true,
						Default:  false,
						// This settings is used as a 'flag' and it does not matter what is set in the
						// state. If it is 'true' - then it means that 'update' procedure must set the
						// VM for customization at next boot and reboot it.
						DiffSuppressFunc: suppressFalse(),
						Description:      "'true' value will cause the VM to reboot on every 'apply' operation",
					},
					"enabled": {
						Type:        schema.TypeBool,
						Optional:    true,
						Computed:    true,
						Description: "'true' value will enable guest customization. It may occur on first boot or when 'force' is used",
					},
					"change_sid": {
						Type:        schema.TypeBool,
						Optional:    true,
						Computed:    true,
						Description: "'true' value will change SID. Applicable only for Windows VMs",
					},
					"allow_local_admin_password": {
						Type:        schema.TypeBool,
						Optional:    true,
						Computed:    true,
						Description: "Allow local administrator password",
					},
					"must_change_password_on_first_login": {
						Type:        schema.TypeBool,
						Optional:    true,
						Computed:    true,
						Description: "Require Administrator to change password on first login",
					},
					"auto_generate_password": {
						Type:        schema.TypeBool,
						Optional:    true,
						Computed:    true,
						Description: "Auto generate password",
					},
					"admin_password": {
						Type:        schema.TypeString,
						Optional:    true,
						Computed:    true,
						Sensitive:   true,
						Description: "Manually specify admin password",
					},
					"number_of_auto_logons": {
						Type:         schema.TypeInt,
						Optional:     true,
						Computed:     true,
						Description:  "Number of times to log on automatically. '0' - disabled.",
						ValidateFunc: validation.IntAtLeast(0),
					},
					"join_domain": {
						Type:        schema.TypeBool,
						Optional:    true,
						Computed:    true,
						Description: "Enable this VM to join a domain",
					},
					"join_org_domain": {
						Type:        schema.TypeBool,
						Optional:    true,
						Computed:    true,
						Description: "Use organization's domain for joining",
					},
					"join_domain_name": {
						Type:        schema.TypeString,
						Optional:    true,
						Computed:    true,
						Description: "Custom domain name for join",
					},
					"join_domain_user": {
						Type:        schema.TypeString,
						Optional:    true,
						Computed:    true,
						Description: "Username for custom domain name join",
					},
					"join_domain_password": {
						Type:        schema.TypeString,
						Optional:    true,
						Computed:    true,
						Sensitive:   true,
						Description: "Password for custom domain name join",
					},
					"join_domain_account_ou": {
						Type:        schema.TypeString,
						Optional:    true,
						Computed:    true,
						Description: "Account organizational unit for domain name join",
					},
					"initscript": {
						Type:        schema.TypeString,
						Optional:    true,
						Computed:    true,
						Description: "Script to run on initial boot or with customization.force=true set",
					},
				},
			},
		},
		"set_extra_config": {
			Type:        schema.TypeSet,
			Optional:    true,
			Description: "A block to set extra configuration key-value pairs",
			Elem: &schema.Resource{
				Schema: map[string]*schema.Schema{
					"key": {
						Type:        schema.TypeString,
						Required:    true,
						Description: "The key of the extra configuration item",
					},
					"value": {
						Type:        schema.TypeString,
						Required:    true,
						Description: "The value of the extra configuration item. Leaving the `value` field empty will result in the item deletion",
					},
				},
			},
		},
		"extra_config": {
			Type:        schema.TypeList,
			Computed:    true,
			Description: "A block to retrieve extra configuration key-value pairs",
			Elem: &schema.Resource{
				Schema: map[string]*schema.Schema{
					"key": {
						Type:        schema.TypeString,
						Computed:    true,
						Description: "The key of the extra configuration item",
					},
					"value": {
						Type:        schema.TypeString,
						Computed:    true,
						Description: "The value of the extra configuration item",
					},
					"required": {
						Type:        schema.TypeBool,
						Computed:    true,
						Description: "Whether the extra configuration item is required",
					},
				},
			},
		},
		"cpu_hot_add_enabled": {
			Type:        schema.TypeBool,
			Optional:    true,
			Default:     false,
			Description: "True if the virtual machine supports addition of virtual CPUs while powered on.",
		},
		"memory_hot_add_enabled": {
			Type:        schema.TypeBool,
			Optional:    true,
			Default:     false,
			Description: "True if the virtual machine supports addition of memory while powered on.",
		},
		"prevent_update_power_off": {
			Type:             schema.TypeBool,
			Optional:         true,
			Default:          false,
			Description:      "True if the update of resource should fail when virtual machine power off needed.",
			DiffSuppressFunc: suppressFieldAfterImport("prevent_update_power_off"),
		},
		"power_cycle_on_placement_policy_change": {
			Type:     schema.TypeBool,
			Optional: true,
			Default:  false,
			Description: "True if a change of 'placement_policy_id' should power off the VM before the change is applied, " +
				"for example to move between hosts with a different CPU vendor. Afterwards the VM is powered on according to 'power_on'",
		},
		"sizing_policy_id": {
			Type:        schema.TypeString,
			Optional:    true,
			Computed:    true, // As it can get populated automatically by VDC default policy
			Description: "VM sizing policy ID. Has to be assigned to Org VDC.",
		},
		"placement_policy_id": {
			Type:        schema.TypeString,
			Optional:    true,
			Computed:    true, // As it can get populated automatically by VDC default policy
			Description: "VM placement policy ID. Has to be assigned to Org VDC.",
		},
		"security_tags": {
			Type:        schema.TypeSet,
			Optional:    true,
			Computed:    true,
			Description: "Security tags to assign to this VM",
			Elem:        &schema.Schema{Type: schema.TypeString},
		},
		"status": {
			Type:        schema.TypeInt,
			Computed:    true,
			Description: "Shows the status code of the VM",
		},
		"status_text": {
			Type:        schema.TypeString,
			Computed:    true,
			Description: "Shows the status of the VM",
		},
		"inherited_metadata": {
			Type:        schema.TypeMap,
			Computed:    true,
			Description: "A map that contains metadata that is automatically added by VCD (10.5.1+) and provides details on the origin of the VM",
		},
		"imported": {
			Type:        schema.TypeBool,
			Computed:    true,
			Description: "Tells whether this resource has been imported",
		},
	}
}

// resourceVcdVAppVmCreate is an entry function for VM within vApp creation. It locks parent vApp and cascades down the
// other functions that need to be run
func resourceVcdVAppVmCreate(_ context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	startTime := time.Now()

	vappName := d.Get("vapp_name").(string)
	if vappName == "" {
		return diag.Errorf("vApp name is mandatory for vApp VM (resource `vcd_vapp_vm`)")
	}
	vmName := d.Get("name").(string)
	util.Logger.Printf("[DEBUG] [VM create] started VM creation in vApp (vApp name: %s, VM Name: %s)", vappName, vmName)

	// vApp lock must be acquired for VMs that are vApp members
	vcdClient := meta.(*VCDClient)
	vcdClient.lockParentVapp(d)
	defer vcdClient.unLockParentVapp(d)

	// If VM is a copy of another VM (has 'copy_from_vm_id' specified), parent vApp lock of source
	// VM must also be acquired because when a copy is being made - that vApp becomes busy
	// For example creating multiple VMs from the same source cannot be done in parallel because VCD
	// will return VDC_RECOMPOSE_VAPP
	isVmCopy := d.Get("copy_from_vm_id").(string) != "" // Copy VM functionality
	if isVmCopy {
		identifier := d.Get("copy_from_vm_id").(string)
		util.Logger.Printf("[DEBUG] [VM create] VM will be copied from %s. Checking if additional lock is needed", identifier)

		destinationOrg, destinationVdc, err := vcdClient.GetOrgAndVdcFromResource(d)
		if err != nil {
			return diag.Errorf("[VM create copy] error retrieving Org: %s", err)
		}

		sourceVm, err := destinationOrg.QueryVmById(identifier)
		if err != nil {
			return diag.Errorf("[VM create copy] error retrieving VM %s by ID: %s", identifier, err)
		}

		parentSourceVapp, err := sourceVm.GetParentVApp()
		if err != nil {
			return diag.Errorf("[VM create copy] error retrieving parent vApp: %s", err)
		}

		// Parent VDC might different than destination VDC
		parentSourceVdc, err := sourceVm.GetParentVdc()
		if err != nil {
			return diag.Errorf("[VM create copy] error retrieving parent VDC: %s", err)
		}

		// Only lock source vApp if its name and parent VDC are different
		// Parent Org will always be the same because one cannot copy VM from different Org
		// There may be a case where source and destination vApp names are the same, but VDCs differ
		if parentSourceVapp.VApp.Name != vappName || parentSourceVdc.Vdc.Name != destinationVdc.Vdc.Name {
			util.Logger.Printf("[DEBUG] [VM create] locking parent vApp for source VM  (Org Name: '%s', VDC Name: '%s', vApp name: '%s', VM Name: '%s')",
				destinationOrg.Org.Name, parentSourceVdc.Vdc.Name, parentSourceVapp.VApp.Name, sourceVm.VM.Name)
			unlock := vcdClient.lockVappWithName(destinationOrg.Org.Name, parentSourceVdc.Vdc.Name, parentSourceVapp.VApp.Name)
			defer unlock()
		} else {
			util.Logger.Printf("[DEBUG] [VM create] not locking parent vApp for source VM because source and destination are the same (Source vApp: '%s', Destination vApp: '%s')  (Source VDC: '%s', Destination VDC: '%s')",
				parentSourceVapp.VApp.Name, parentSourceVdc.Vdc.Name, parentSourceVdc.Vdc.Name, destinationVdc.Vdc.Name)
		}
	}

	diags := genericResourceVmCreate(d, meta, vappVmType)
	// We need to check if there were errors, as genericResourceVmCreate can also return a warning
	if diags.HasError() {
		return diags
	}

	timeElapsed := time.Since(startTime)
	util.Logger.Printf("[DEBUG] [VM create] finished VM creation in vApp  (vApp name: %s, VM Name: %s) [took %f seconds]", vappName, vmName, timeElapsed.Seconds())

	if len(diags) != 0 {
		return append(diags, genericVcdVmRead(d, meta, "create")...)
	}
	dSet(d, "imported", false)
	return genericVcdVmRead(d, meta, "create")
}

// genericResourceVmCreate does the following:
// * Executes VM create functions based on the type of VM (standalone or vApp member)
// * Runs additional customization functions which are common for all 4 types of VMs
func genericResourceVmCreate(d *schema.ResourceData, meta interface{}, vmType typeOfVm) diag.Diagnostics {
	diags := diag.Diagnostics{}
	vcdClient := meta.(*VCDClient)

	// Deprecated: If at least Catalog Name and Template name are set - a VM from vApp template is being created
	isVmFromTemplateDeprecated := d.Get("catalog_name").(string) != "" && d.Get("template_name").(string) != ""

	isVmFromTemplate := d.Get("vapp_template_id").(string) != ""
	isVmCopy := d.Get("copy_from_vm_id").(string) != "" // Copy VM functionality
	isEmptyVm := !isVmFromTemplate && !isVmFromTemplateDeprecated && !isVmCopy

	////////////////////////////////////////////////////////////////////////////////////////////////
	// This part of code conditionally calls functions for VM creation from template and empty VMs
	// Each of these functions internally can handle both standalone VMs and VMs in vApp
	////////////////////////////////////////////////////////////////////////////////////////////////

	var err error
	var vm *govcd.VM
	switch {
	case isVmFromTemplateDeprecated || isVmFromTemplate:
		util.Logger.Printf("[DEBUG] [VM create] creating VM from template")
		vm, err = createVmFromImage(d, meta, vmType, vmSourceCatalogTemplate)
		if err != nil {
			return diag.Errorf("error creating VM from template: %s", err)
		}
	case isVmCopy:
		util.Logger.Printf("[DEBUG] [VM create] creating VM copy")
		vm, err = createVmFromImage(d, meta, vmType, vmSourceVmCopy)
		if err != nil {
			return diag.Errorf("error creating VM copy: %s", err)
		}
	case isEmptyVm:
		util.Logger.Printf("[DEBUG] [VM create] creating empty VM")
		vm, err = createVmEmpty(d, meta, vmType)
		if err != nil {
			return diag.Errorf("error creating empty VM: %s", err)
		}
	default:
		return diag.Errorf("unknown VM type")
	}

	////////////////////////////////////////////////////////////////////////////////////////////////
	// This part of code performs any additional operations that should be applied to all 4 VM types
	// and could not be applied during initial create VM API call.
	// Note. The final call should be VM power management.
	//
	// IMPORTANT. If any of the functions change VM structure, be sure to refresh `vm` structure so
	// that the next function does not accidentally apply old values.
	////////////////////////////////////////////////////////////////////////////////////////////////

	if err = vm.Refresh(); err != nil {
		return diag.Errorf("error refreshing VM: %s", err)
	}

	// supportsFirmware is a helper variable to not repeat the same API checking calls
	supportsFirmware := vcdClient.Client.APIVCDMaxVersionIs(">=37.1")
	firmware := vm.VM.VmSpecSection.Firmware

	bootOptions := &types.BootOptions{}
	if bootDelay, ok := d.GetOk("boot_options.0.boot_delay"); ok {
		bootOptions.BootDelay = addrOf(bootDelay.(int))
	}
	if bootRetryDelay, ok := d.GetOk("boot_options.0.boot_retry_delay"); ok {
		bootOptions.BootRetryDelay = addrOf(bootRetryDelay.(int))
	}
	if bootRetryEnabled, ok := d.GetOk("boot_options.0.boot_retry_enabled"); ok {
		bootOptions.BootRetryEnabled = addrOf(bootRetryEnabled.(bool))
	}
	if efiSecureBoot, ok := d.GetOk("boot_options.0.efi_secure_boot"); ok {
		bootOptions.EfiSecureBootEnabled = addrOf(efiSecureBoot.(bool))
	}
	if enterBiosSetup, ok := d.GetOk("boot_options.0.enter_bios_setup_on_next_boot"); ok {
		bootOptions.EnterBiosSetup = addrOf(enterBiosSetup.(bool))
		if enterBiosSetup.(bool) && d.Get("power_on").(bool) {
			diags = append(diags, diag.Diagnostic{
				Severity: diag.Warning,
				Summary: fmt.Sprintf("%s: After the VM powers on, the enter_bios_setup_on_next_boot flag will be set"+
					"back to false by VCD and cause an inconsistent plan.", vm.VM.Name),
			})
		}
	}
	if efiSecureBoot, ok := d.GetOk("boot_options.0.efi_secure_boot"); ok {
		if firmware != "efi" {
			return diag.Errorf("error: EFI secure boot can only be used with EFI firmware (found %s)", firmware)
		}
		bootOptions.EfiSecureBootEnabled = addrOf(efiSecureBoot.(bool))
	}
	if !supportsFirmware && (bootOptions.BootRetryDelay != nil || bootOptions.BootRetryEnabled != nil) {
		return diag.Errorf("boot retry option is only available in VCD 10.4.1+")
	}
	_, err = vm.UpdateBootOptions(bootOptions)
	if err != nil {
		return diag.Errorf("error updating boot options of a VM: %s", err)
	}

	err = vm.Refresh()
	if err != nil {
		return diag.Errorf("error refreshing VM: %s", err)
	}

	// Handle Metadata
	// Such schema fields are processed:
	// * metadata
	err = createOrUpdateMetadata(d, vm, "metadata")
	if err != nil {
		return diag.Errorf("error setting metadata: %s", err)
	}

	// Handle Hardware Virtualization setting (used for hypervisor nesting)
	// Such schema fields are processed:
	// * expose_hardware_virtualization
	err = handleExposeHardwareVirtualization(d, vm)
	if err != nil {
		return diag.Errorf("error updating hardware virtualization setting: %s", err)
	}

	// Handle Guest Properties
	// Such schema fields are processed:
	// * guest_properties
	err = addRemoveGuestProperties(d, vm)
	if err != nil {
		return diag.Errorf("error setting guest properties: %s", err)
	}

	err = addRemoveExtraConfiguration(d, vm)
	if err != nil {
		return diag.Errorf("error setting extra configuration: %s", err)
	}

	// vm.VM structure contains ProductSection, so it needs to be refreshed after
	// `addRemoveGuestProperties`
	if err = vm.Refresh(); err != nil {
		return diag.Errorf("error refreshing VM: %s", err)
	}

	// Handle Guest Customization Section
	// Such schema fields are processed:
	// * customization
	// * computer_name
	// * name
	err = updateGuestCustomizationSetting(d, vm)
	if err != nil {
		return diag.Errorf("error setting guest customization during creation: %s", err)
	}

	// vm.VM structure contains GuestCustomizationSection so it needs to be refreshed after
	// `updateGuestCustomizationSetting`
	if err = vm.Refresh(); err != nil {
		return diag.Errorf("error refreshing VM: %s", err)
	}

	// Explicitly setting CPU and Memory Hot Add settings
	// Note. VM Creation bodies allow specifying these values, but they are ignored therefore using
	// an explicit "/vmCapabilities" API endpoint
	// Such schema fields are processed:
	// * cpu_hot_add_enabled
	// * memory_hot_add_enabled
	_, err = vm.UpdateVmCpuAndMemoryHotAdd(d.Get("cpu_hot_add_enabled").(bool), d.Get("memory_hot_add_enabled").(bool))
	if err != nil {
		return diag.Errorf("error setting VM CPU/Memory HotAdd capabilities: %s", err)
	}

	// Explicit refresh after updating VM CPU and Memory Hot Add
	err = vm.Refresh()
	if err != nil {
		return diag.Errorf("error refreshing VM: %s", err)
	}

	// Independent disk handling
	// Such schema fields are processed:
	// * disk
	_, vdc, err := vcdClient.GetOrgAndVdcFromResource(d)
	if err != nil {
		return diag.Errorf(errorRetrievingOrgAndVdc, err)
	}
	err = attachDetachIndependentDisks(d, *vm, vdc)
	if err != nil {
		return diag.Errorf("error attaching-detaching independent disks when creating VM : %s", err)
	}

	// Handle Advanced compute settings CPU and Memory shares, limits and reservation
	// Such schema fields are processed:
	// * memory_priority
	// * memory_limit
	// * memory_shares
	// * memory_reservation
	// * cpu_priority
	// * cpu_limit
	// * cpu_shares
	// * cpu_reservation
	// Note. vm.Refresh happens inside `updateAdvancedComputeSettings`
	err = updateAdvancedComputeSettings(d, vm)
	if err != nil {
		return diag.Errorf("error applying advanced compute settings for VM %s : %s", vm.VM.Name, err)
	}

	// Handle VM Security Tags settings
	// Such schema fields are processed:
	// * security_tags
	if _, isSet := d.GetOk("security_tags"); isSet {
		err = createOrUpdateVmSecurityTags(d, vm)
		if err != nil {
			return diag.Errorf("[VM create] error creating security tags for VM %s : %s", vm.VM.Name, err)
		}
	}

	////////////////////////////////////////////////////////////////////////////////////////////////
	// VM power on handling is the last step, no other VM adjustment operations should be performed
	// after this
	////////////////////////////////////////////////////////////////////////////////////////////////

	// By default, the VM is created in POWERED_OFF state
	if d.Get("power_on").(bool) {
		// When customization is requested VM must be un-deployed before starting it
		customizationNeeded := isForcedCustomization(d.Get("customization"))
		if customizationNeeded {
			log.Printf("[TRACE] Powering on VM %s with forced customization", vm.VM.Name)
			err := vm.PowerOnAndForceCustomization()
			if err != nil {
				return diag.Errorf("failed powering on with customization: %s", err)
			}
		} else {
			task, err := vm.PowerOn()
			if err != nil {
				return diag.Errorf("error powering on: %s", err)
			}
			err = task.WaitTaskCompletion()
			if err != nil {
				return diag.Errorf(errorCompletingTask, err)
			}
		}

	}
	////////////////////////////////////////////////////////////////////////////////////////////////
	// VM power on handling was the last step, no other VM adjustment operations should be performed
	////////////////////////////////////////////////////////////////////////////////////////////////

	// Read function is called in wrapper functions `resourceVcdVAppVmCreate` and
	// `resourceVcdStandaloneVmCreate`
	if len(diags) != 0 {
		return diags
	}
	return nil
}

// createVmFromImage is responsible for create VMs from template of two types:
// * Standalone VMs
// * VMs inside vApp (vApp VMs)
//
// Code flow has 3 layers:
// 1. Lookup common information, required for both types of VMs (Standalone and vApp child). Things such as
//   - VM Source Image - Catalog Template or VM (for VM Copy operation) to be used
//   - Network adapter configuration
//   - Storage profile configuration
//   - VM compute policy configuration
//
// 2. Perform VM creation operation based on type in separate switch/case
//   - standaloneVmType
//   - vAppVmType
//
// # This part includes defining initial structures for VM and also any explicitly required operations for that type of VM
//
// 3. Perform additional operations which are common for both types of VMs
//
// Note. VM Power ON (if it wasn't disabled in HCL configuration) occurs as last step after all configuration is done.
func createVmFromImage(d *schema.ResourceData, meta interface{}, vmType typeOfVm, sourceImageType vmImageSource) (*govcd.VM, error) {
	vcdClient := meta.(*VCDClient)

	// Step 1 - lookup common information
	org, vdc, err := vcdClient.GetOrgAndVdcFromResource(d)
	if err != nil {
		return nil, fmt.Errorf(errorRetrievingOrgAndVdc, err)
	}

	// Non empty VMs can be based on one of two things:
	// * Catalog VM template (regular way for creating VMs)
	// * Already running VM templates (VM Copy)
	vmSourceImage, err := getVmSourceImage(sourceImageType, d, vcdClient, org, vdc)
	if err != nil {
		return nil, err
	}

	// Look up vApp before setting up network configuration. Having a vApp set, will enable
	// additional network availability in vApp validations in `networksToConfig` function.
	// It is only possible for vApp VMs, as empty VMs will get their hidden vApps created after the
	// VM is created.
	var vapp *govcd.VApp
	if vmType == vappVmType {
		vappName := d.Get("vapp_name").(string)
		vapp, err = vdc.GetVAppByName(vappName, false)
		if err != nil {
			return nil, fmt.Errorf("[VM create] error finding vApp %s: %s", vappName, err)
		}
	}

	// Build up network configuration
	networkConnectionSection, err := networksToConfig(d, vapp)
	if err != nil {
		return nil, fmt.Errorf("unable to process network configuration: %s", err)
	}
	util.Logger.Printf("[VM create] networkConnectionSection %# v", pretty.Formatter(networkConnectionSection))

	// Lookup storage profile reference if it was specified
	storageProfilePtr, err := lookupStorageProfile(d, vdc)
	if err != nil {
		return nil, fmt.Errorf("error finding storage profile: %s", err)
	}

	// Look up compute policies
	sizingPolicy, err := lookupComputePolicy(d, vcdClient, "sizing_policy_id")
	if err != nil {
		return nil, fmt.Errorf("error finding sizing policy: %s", err)
	}
	placementPolicy, err := lookupComputePolicy(d, vcdClient, "placement_policy_id")
	if err != nil {
		return nil, fmt.Errorf("error finding placement policy: %s", err)
	}
	var vmComputePolicy *types.ComputePolicy
	if sizingPolicy != nil || placementPolicy != nil {
		vmComputePolicy = &types.ComputePolicy{}
		if sizingPolicy != nil {
			vmComputePolicy.VmSizingPolicy = &types.Reference{HREF: sizingPolicy.Href}
		}
		if placementPolicy != nil {
			vmComputePolicy.VmPlacementPolicy = &types.Reference{HREF: placementPolicy.Href}
		}
	}

	var vm *govcd.VM
	vmName := d.Get("name").(string)

	// Step 2 - perform VM creation operation based on type
	// VM creation uses different structure depending on if it is a standaloneVmType or vappVmType
	// These structures differ and one might accept all required parameters, while other
	switch vmType {
	case standaloneVmType:
		standaloneVmParams := types.InstantiateVmTemplateParams{
			Xmlns:            types.XMLNamespaceVCloud,
			Name:             vmName, // VM name post creation
			PowerOn:          false,  // VM will be powered on after all configuration is done
			AllEULAsAccepted: d.Get("accept_all_eulas").(bool),
			ComputePolicy:    vmComputePolicy,
			SourcedVmTemplateItem: &types.SourcedVmTemplateParams{
				Source: vmSourceImage,
				VmGeneralParams: &types.VMGeneralParams{
					Description: d.Get("description").(string),
				},
				VmTemplateInstantiationParams: &types.InstantiationParams{
					// If a MAC address is specified for NIC - it does not get set with this call,
					// therefore an additional `vm.UpdateNetworkConnectionSection` is required.
					NetworkConnectionSection: &networkConnectionSection,
				},
				StorageProfile: storageProfilePtr,
			},
		}

		util.Logger.Printf("%# v", pretty.Formatter(standaloneVmParams))
		vm, err = vdc.CreateStandaloneVMFromTemplate(&standaloneVmParams)
		if err != nil {
			d.SetId("")
			return nil, fmt.Errorf("[VM creation] error creating standalone VM from template %s : %s", vmName, err)
		}

		d.SetId(vm.VM.ID)

		util.Logger.Printf("[VM create] VM from template after creation %# v", pretty.Formatter(vm.VM))
		vapp, err = vm.GetParentVApp()
		if err != nil {
			// The VM was already created, so its ID must be kept in state
			return nil, fmt.Errorf("[VM creation] error retrieving vApp from standalone VM %s : %s", vmName, err)
		}
		util.Logger.Printf("[VM create] vApp after creation %# v", pretty.Formatter(vapp.VApp))
		dSet(d, "vapp_name", vapp.VApp.Name)
		dSet(d, "vapp_id", vapp.VApp.ID)
		dSet(d, "vm_type", string(standaloneVmType))

	////////////////////////////////////////////////////////////////////////////////////////////
	// This part of code handles additional VM create operations, which can not be set during
	// initial VM creation.
	// __Explicitly__ template based Standalone VMs are addressed here.
	////////////////////////////////////////////////////////////////////////////////////////////

	case vappVmType:
		vappName := d.Get("vapp_name").(string)
		vapp, err = vdc.GetVAppByName(vappName, false)
		if err != nil {
			return nil, fmt.Errorf("[VM create] error finding vApp %s: %s", vappName, err)
		}

		vappVmParams := &types.ReComposeVAppParams{
			Ovf:              types.XMLNamespaceOVF,
			Xsi:              types.XMLNamespaceXSI,
			Xmlns:            types.XMLNamespaceVCloud,
			AllEULAsAccepted: d.Get("accept_all_eulas").(bool),
			Name:             vapp.VApp.Name,
			PowerOn:          false, // VM will be powered on after all configuration is done
			SourcedItem: &types.SourcedCompositionItemParam{
				Source: &types.Reference{
					HREF: vmSourceImage.HREF,
					Name: vmName, // This VM name defines the VM name after creation
				},
				VMGeneralParams: &types.VMGeneralParams{
					Description: d.Get("description").(string),
				},
				InstantiationParams: &types.InstantiationParams{
					// If a MAC address is specified for NIC - it does not get set with this call,
					// therefore an additional `vm.UpdateNetworkConnectionSection` is required.
					NetworkConnectionSection: &networkConnectionSection,
				},
				ComputePolicy:  vmComputePolicy,
				StorageProfile: storageProfilePtr,
			},
		}

		vm, err = vapp.AddRawVM(vappVmParams)
		if err != nil {
			d.SetId("")
			return nil, fmt.Errorf("[VM creation] error getting VM %s : %s", vmName, err)
		}

		d.SetId(vm.VM.ID)
		dSet(d, "vm_type", string(vappVmType))

	////////////////////////////////////////////////////////////////////////////////////////////
	// This part of code handles additional VM create operations, which can not be set during
	// initial VM creation.
	// __Explicitly__ template based vApp VMs are addressed here.
	////////////////////////////////////////////////////////////////////////////////////////////

	default:
		return nil, fmt.Errorf("unknown VM type %s", vmType)
	}

	////////////////////////////////////////////////////////////////////////////////////////////////
	// This part of code handles additional VM create operations, which can not be set during
	// initial VM creation.
	// __Only__ template based VMs and VM Copies are addressed here.
	////////////////////////////////////////////////////////////////////////////////////////////////

	// If a MAC address is specified for NIC - it does not get set with initial create call therefore
	// running additional update call to make sure it is set correctly

	err = vm.UpdateNetworkConnectionSection(&networkConnectionSection)
	if err != nil {
		return nil, fmt.Errorf("unable to setup network configuration for empty VM %s", err)
	}

	// Refresh VM to have the latest structure
	if err := vm.Refresh(); err != nil {
		return nil, fmt.Errorf("error refreshing VM %s : %s", vmName, err)
	}

	// Check if disk consolidation is requested - it is a required operation in fast provisioned
	// VDCs when override_template_disk tries to increase disk size, but there can also be other use
	// cases.
	// Such fields are processed:
	// * consolidate_disks_on_create
	//
	// Note. Consolidating disks requires "vApp: VM Migrate, Force Undeploy, Relocate, Consolidate"
	// right
	if d.Get("consolidate_disks_on_create").(bool) {
		util.Logger.Printf("[INFO] disk consolidation is requested with field 'consolidate_disks_on_create': %s", err)
		err := vm.ConsolidateDisks()
		if err != nil {
			return nil, fmt.Errorf("error occurred while consolidating disks for VM '%s': %s", vm.VM.Name, err)
		}
	}

	if err := vm.Refresh(); err != nil {
		return nil, fmt.Errorf("error refreshing VM %s : %s", vmName, err)
	}

	// update existing internal disks in template (it is only applicable to VMs created
	// Such fields are processed:
	// * override_template_disk
	err = updateTemplateInternalDisks(d, meta, *vm)
	if err != nil {
		dSet(d, "override_template_disk", nil)
		return nil, fmt.Errorf("error managing internal disks : %s", err)
	}

	if err := vm.Refresh(); err != nil {
		return nil, fmt.Errorf("error refreshing VM %s : %s", vmName, err)
	}

	// OS Type and Hardware version should only be changed if specified. (Only applying to VMs from
	// templates as empty VMs require this by default)
	// Such fields are processed:
	// * os_type
	// * hardware_version
	// * firmware
	err = updateHardwareVersionOsTypeAndFirmware(vcdClient, d, vm)
	if err != nil {
		return nil, fmt.Errorf("error updating hardware version and OS type : %s", err)
	}

	if err := vm.Refresh(); err != nil {
		return nil, fmt.Errorf("error refreshing VM %s : %s", vmName, err)
	}

	// Template VMs require CPU/Memory setting
	// Lookup CPU values either from schema or from sizing policy. If nothing is set - it will be
	// inherited from template
	var cpuCores, cpuCoresPerSocket *int
	var memory *int64
	if sizingPolicy != nil {
		cpuCores, cpuCoresPerSocket, memory, err = getCpuMemoryValues(d, sizingPolicy.VdcComputePolicyV2)
	} else {
		cpuCores, cpuCoresPerSocket, memory, err = getCpuMemoryValues(d, nil)
	}
	if err != nil {
		return nil, fmt.Errorf("error getting CPU/Memory compute values: %s", err)
	}

	if cpuCores != nil || cpuCoresPerSocket != nil {
		err = vm.ChangeCPUAndCoreCount(cpuCores, cpuCoresPerSocket)
		if err != nil {
			return nil, fmt.Errorf("error changing CPU settings: %s", err)
		}

		if err := vm.Refresh(); err != nil {
			return nil, fmt.Errorf("error refreshing VM %s : %s", vmName, err)
		}
	}

	if memory != nil {
		err = vm.ChangeMemory(*memory)
		if err != nil {
			return nil, fmt.Errorf("error setting memory size from schema for VM from template: %s", err)
		}

		if err := vm.Refresh(); err != nil {
			return nil, fmt.Errorf("error refreshing VM %s : %s", vmName, err)
		}
	}

	return vm, nil
}

// createVmEmpty is responsible for creating empty VMs of two types:
// * Standalone VMs
// * VMs inside vApp (vApp VMs)
//
// Code flow has 3 layers:
// 1. Lookup common information, required for both types of VMs (Standalone and vApp child). Things such as
//   - OS Type
//   - Hardware version
//   - Storage profile configuration
//   - VM compute policy configuration
//   - Boot image
//
// 2. Perform VM creation operation based on type in separate switch/case
//   - standaloneVmType
//   - vAppVmType
//
// # This part includes defining initial structures for VM and also any explicitly required operations for that type of VM
//
// 3. Perform additional operations which are common for both types of VMs
//
// Note. VM Power ON (if it wasn't disabled in HCL configuration) occurs as last step after all configuration is done.
func createVmEmpty(d *schema.ResourceData, meta interface{}, vmType typeOfVm) (*govcd.VM, error) {
	util.Logger.Printf("[TRACE] Creating empty VM: %s", d.Get("name").(string))

	vcdClient := meta.(*VCDClient)
	org, vdc, err := vcdClient.GetOrgAndVdcFromResource(d)
	if err != nil {
		return nil, fmt.Errorf(errorRetrievingOrgAndVdc, err)
	}

	var vapp *govcd.VApp

	if vmType == vappVmType {
		vappName := d.Get("vapp_name").(string)
		vapp, err = vdc.GetVAppByName(vappName, false)
		if err != nil {
			return nil, fmt.Errorf("[VM create] error finding vApp for empty VM %s: %s", vappName, err)
		}
	}

	var ok bool
	var osType interface{}

	if osType, ok = d.GetOk("os_type"); !ok {
		return nil, fmt.Errorf("`os_type` is required when creating empty VM")
	}

	var hardWareVersion interface{}
	if hardWareVersion, ok = d.GetOk("hardware_version"); !ok {
		return nil, fmt.Errorf("`hardware_version` is required when creating empty VM")
	}

	// supportsFirmware is a helper variable to not repeat the same API checking calls
	supportsFirmware := vcdClient.Client.APIVCDMaxVersionIs(">=37.1")

	// There are four scenarios:
	// 1. If firmware is set and VCD is 10.4.1 or newer, we keep the set value
	// 2. If firmware is unset and VCD is 10.4.1 or newer, we set it to BIOS as it is required by the API
	// 3. If firmware is set and VCD is 10.4.0 or older, we return an error
	// 4. If firmware is unset and VCD is 10.4.0 or older, we pass
	var firmware interface{}
	if firmware, ok = d.GetOk("firmware"); ok {
		if !supportsFirmware {
			return nil, fmt.Errorf("firmware is supported in VCD 10.4.1+")
		}
	} else {
		if supportsFirmware {
			firmware = "bios"
		}
	}

	// Additional checks if the hardware version and OS support new Firmware and BootOptions fields (37.1+)
	if supportsFirmware {
		hwVersion, err := vdc.GetHardwareVersion(hardWareVersion.(string))
		if err != nil {
			return nil, fmt.Errorf("error getting hardware version: %s", err)
		}

		os, err := vdc.FindOsFromId(hwVersion, osType.(string))
		if err != nil {
			return nil, fmt.Errorf("error finding given OS type: %s", err)
		}

		if !contains(os.SupportedFirmware, firmware.(string)) {
			return nil, fmt.Errorf("provided `os_type` doesn't support provided firmware")
		}
	}

	var computerName interface{}
	if computerName, ok = d.GetOk("computer_name"); !ok {
		return nil, fmt.Errorf("`computer_name` is required when creating empty VM")
	}

	_, bootImageIdSet := d.GetOk("boot_image_id")
	_, bootImageName := d.GetOk("boot_image")
	var bootImage *types.Media
	if bootImageIdSet || bootImageName {
		var bootMediaIdentifier string
		var mediaRecord *govcd.MediaRecord
		var err error
		if bootImageIdSet {
			bootMediaIdentifier = d.Get("boot_image_id").(string)
			mediaRecord, err = vcdClient.QueryMediaById(bootMediaIdentifier)
		} else {
			// Deprecated way of using media item
			bootMediaIdentifier = d.Get("boot_image").(string)
			var catalogName interface{}
			if catalogName, ok = d.GetOk("catalog_name"); !ok {
				return nil, fmt.Errorf("`catalog_name` is required when creating empty VM with boot_image")
			}
			var catalog *govcd.Catalog
			catalog, err = org.GetCatalogByName(catalogName.(string), false)
			if err != nil {
				return nil, fmt.Errorf("error finding catalog %s: %s", catalogName, err)
			}
			mediaRecord, err = catalog.QueryMedia(bootMediaIdentifier)
		}
		if err != nil {
			return nil, fmt.Errorf("[VM creation] error getting boot image %s: %s", bootMediaIdentifier, err)
		}

		// This workaround is to check that the Media file is synchronized in catalog, even if it isn't an iso
		// file. It's not officially documented that IsIso==true means that, but it's the only way we have at the moment.
		if !mediaRecord.MediaRecord.IsIso {
			return nil, fmt.Errorf("[VM creation] error getting boot image %s: Media is not synchronized in the catalog", bootMediaIdentifier)
		}

		bootImage = &types.Media{HREF: mediaRecord.MediaRecord.HREF}
	}

	storageProfilePtr, err := lookupStorageProfile(d, vdc)
	if err != nil {
		return nil, fmt.Errorf("error finding storage profile: %s", err)
	}

	customizationSection := &types.GuestCustomizationSection{}
	customizationSection.ComputerName = computerName.(string)

	// Process parameters from 'customization' block
	updateCustomizationSection(d.Get("customization"), d, customizationSection)

	isVirtualCpuType64 := strings.Contains(d.Get("os_type").(string), "64")
	virtualCpuType := "VM32"
	if isVirtualCpuType64 {
		virtualCpuType = "VM64"
	}

	// Look up compute policies
	sizingPolicy, err := lookupComputePolicy(d, vcdClient, "sizing_policy_id")
	if err != nil {
		return nil, fmt.Errorf("error finding sizing policy: %s", err)
	}
	placementPolicy, err := lookupComputePolicy(d, vcdClient, "placement_policy_id")
	if err != nil {
		return nil, fmt.Errorf("error finding placement policy: %s", err)
	}
	var vmComputePolicy *types.ComputePolicy
	if sizingPolicy != nil || placementPolicy != nil {
		vmComputePolicy = &types.ComputePolicy{}
		if sizingPolicy != nil {
			vmComputePolicy.VmSizingPolicy = &types.Reference{HREF: sizingPolicy.Href}
		}
		if placementPolicy != nil {
			vmComputePolicy.VmPlacementPolicy = &types.Reference{HREF: placementPolicy.Href}
		}
	}

	// Lookup CPU/Memory parameters
	var cpuCores, cpuCoresPerSocket *int
	var memory *int64
	if sizingPolicy != nil {
		cpuCores, cpuCoresPerSocket, memory, err = getCpuMemoryValues(d, sizingPolicy.VdcComputePolicyV2)
	} else {
		cpuCores, cpuCoresPerSocket, memory, err = getCpuMemoryValues(d, nil)
	}
	if err != nil {
		return nil, fmt.Errorf("error getting CPU/Memory compute values: %s", err)
	}
	// Wrap memory definition into a suitable construct if it is set
	var memoryResourceMb *types.MemoryResourceMb
	if memory != nil {
		memoryResourceMb = &types.MemoryResourceMb{Configured: *memory}
	}

	vmName := d.Get("name").(string)
	var newVm *govcd.VM

	switch vmType {
	case standaloneVmType:
		var mediaReference *types.Reference
		if bootImage != nil {
			mediaReference = &types.Reference{
				HREF: bootImage.HREF,
				ID:   bootImage.ID,
				Type: bootImage.Type,
				Name: bootImage.Name,
			}
		}
		params := types.CreateVmParams{
			Xmlns:       types.XMLNamespaceVCloud,
			Name:        vmName,
			PowerOn:     false, // Power on is handled at the end of VM creation process
			Description: d.Get("description").(string),
			CreateVm: &types.Vm{
				Name:          vmName,
				ComputePolicy: vmComputePolicy,
				// BUG in VCD, do not allow empty NetworkConnectionSection, so we pass simplest
				// network configuration and after VM created update with real config
				NetworkConnectionSection: &types.NetworkConnectionSection{
					PrimaryNetworkConnectionIndex: 0,
					NetworkConnection: []*types.NetworkConnection{
						{Network: "none", NetworkConnectionIndex: 0, IPAddress: "any", IsConnected: false, IPAddressAllocationMode: "NONE"}},
				},
				VmSpecSection: &types.VmSpecSection{
					Modified:          addrOf(true),
					Info:              "Virtual Machine specification",
					OsType:            osType.(string),
					CpuResourceMhz:    &types.CpuResourceMhz{Configured: 0},
					NumCpus:           cpuCores,
					NumCoresPerSocket: cpuCoresPerSocket,
					MemoryResourceMb:  memoryResourceMb,
					Firmware:          firmware.(string),
					// can be created with resource internal_disk
					DiskSection:     &types.DiskSection{DiskSettings: []*types.DiskSettings{}},
					HardwareVersion: &types.HardwareVersion{Value: hardWareVersion.(string)}, // need support older version vCD
					VirtualCpuType:  virtualCpuType,
				},
				GuestCustomizationSection: customizationSection,
				StorageProfile:            storageProfilePtr,
			},
			Media: mediaReference,
		}

		newVm, err = vdc.CreateStandaloneVm(&params)
		if err != nil {
			return nil, err
		}
		// VM created - store its ID
		d.SetId(newVm.VM.ID)
		dSet(d, "vm_type", string(standaloneVmType))

	////////////////////////////////////////////////////////////////////////////////////////////
	// This part of code handles additional VM create operations, which can not be set during
	// initial VM creation.
	// __Explicitly__ empty  Standalone VMs are addressed here.
	////////////////////////////////////////////////////////////////////////////////////////////

	case vappVmType:
		recomposeVAppParamsForEmptyVm := &types.RecomposeVAppParamsForEmptyVm{
			XmlnsVcloud: types.XMLNamespaceVCloud,
			XmlnsOvf:    types.XMLNamespaceOVF,
			PowerOn:     false, // Power on is handled at the end of VM creation process
			CreateItem: &types.CreateItem{
				Name: vmName,
				// BUG in VCD, do not allow empty NetworkConnectionSection, so we pass simplest
				// network configuration and after VM created update with real config
				NetworkConnectionSection: &types.NetworkConnectionSection{
					PrimaryNetworkConnectionIndex: 0,
					NetworkConnection: []*types.NetworkConnection{
						{Network: "none", NetworkConnectionIndex: 0, IPAddress: "any", IsConnected: false, IPAddressAllocationMode: "NONE"}},
				},
				StorageProfile:            storageProfilePtr,
				ComputePolicy:             vmComputePolicy,
				Description:               d.Get("description").(string),
				GuestCustomizationSection: customizationSection,
				VmSpecSection: &types.VmSpecSection{
					Modified:          addrOf(true),
					Info:              "Virtual Machine specification",
					OsType:            osType.(string),
					NumCpus:           cpuCores,
					NumCoresPerSocket: cpuCoresPerSocket,
					MemoryResourceMb:  memoryResourceMb,
					// can be created with resource internal_disk
					DiskSection:     &types.DiskSection{DiskSettings: []*types.DiskSettings{}},
					HardwareVersion: &types.HardwareVersion{Value: hardWareVersion.(string)}, // need support older version vCD
					VirtualCpuType:  virtualCpuType,
					Firmware:        firmware.(string),
				},
				BootImage: bootImage,
			},
		}

		util.Logger.Printf("[VM create - add empty VM] recomposeVAppParamsForEmptyVm %# v", pretty.Formatter(recomposeVAppParamsForEmptyVm))
		newVm, err = vapp.AddEmptyVm(recomposeVAppParamsForEmptyVm)
		if err != nil {
			return nil, fmt.Errorf("[VM creation] error creating VM %s : %s", vmName, err)
		}
		// VM created - store its ID
		d.SetId(newVm.VM.ID)
		dSet(d, "vm_type", string(vappVmType))

	////////////////////////////////////////////////////////////////////////////////////////////
	// This part of code handles additional VM create operations, which can not be set during
	// initial VM creation.
	// __Explicitly__ empty vApp VMs are addressed here.
	////////////////////////////////////////////////////////////////////////////////////////////

	default:
		return nil, fmt.Errorf("unknown VM type %s", vmType)
	}

	////////////////////////////////////////////////////////////////////////////////////////////////
	// This part of code handles additional VM create operations, which can not be set during
	// initial VM creation.
	// __Only__ empty VMs are addressed here.
	////////////////////////////////////////////////////////////////////////////////////////////////

	util.Logger.Printf("[VM create] VM after creation %# v", pretty.Formatter(newVm.VM))
	vapp, err = newVm.GetParentVApp()
	if err != nil {
		return nil, fmt.Errorf("[VM creation] error retrieving vApp from standalone VM %s : %s", vmName, err)
	}
	util.Logger.Printf("[VM create] vApp after creation %# v", pretty.Formatter(vapp.VApp))
	dSet(d, "vapp_name", vapp.VApp.Name)
	dSet(d, "vapp_id", vapp.VApp.ID)

	// Due to the Bug in VCD, VM creation works only with Org VDC networks, not vApp networks - we
	// setup network configuration with update.

	// firstly cleanup dummy network as network adapter type can't be changed
	err = newVm.UpdateNetworkConnectionSection(&types.NetworkConnectionSection{})
	if err != nil {
		return nil, fmt.Errorf("unable to setup network configuration for empty VM %s", err)
	}

	networkConnectionSection, err := networksToConfig(d, vapp)
	if err != nil {
		return nil, fmt.Errorf("unable to setup network configuration for empty VM: %s", err)
	}

	// add real network configuration
	err = newVm.UpdateNetworkConnectionSection(&networkConnectionSection)
	if err != nil {
		return nil, fmt.Errorf("unable to setup network configuration for empty VM %s", err)
	}

	return newVm, nil
}

func resourceVcdVAppVmUpdate(_ context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	return genericResourceVcdVmUpdate(d, meta, vappVmType)
}

func genericResourceVcdVmUpdate(d *schema.ResourceData, meta interface{}, vmType typeOfVm) diag.Diagnostics {
	log.Printf("[DEBUG] [VM update] started with lock")
	vcdClient := meta.(*VCDClient)

	// When there is more then one VM in a vApp Terraform will try to parallelise their creation.
	// However, vApp throws errors when simultaneous requests are executed.
	// To avoid them, below block is using mutex as a workaround,
	// so that the one vApp VMs are created not in parallelisation.

	if vmType == vappVmType {
		vcdClient.lockParentVapp(d)
		defer vcdClient.unLockParentVapp(d)
	}

	// Exit early only if "network_dhcp_wait_seconds" is changed because this field only supports
	// update so that its value can be written into statefile and be accessible in read function
	if onlyHasChange("network_dhcp_wait_seconds", vmSchemaFunc(vmType), d) {
		log.Printf("[DEBUG] [VM update] exiting early because only 'network_dhcp_wait_seconds' has change")
		return genericVcdVmRead(d, meta, "update")
	}
	// Same for "power_cycle_on_placement_policy_change", which only changes how a later placement policy change is applied
	if onlyHasChange("power_cycle_on_placement_policy_change", vmSchemaFunc(vmType), d) {
		log.Printf("[DEBUG] [VM update] exiting early because only 'power_cycle_on_placement_policy_change' has change")
		return genericVcdVmRead(d, meta, "update")
	}

	err := resourceVmHotUpdate(d, meta, vmType)
	if err != nil {
		return err
	}

	return resourceVcdVAppVmUpdateExecute(d, meta, "update", vmType, nil)
}

func resourceVmHotUpdate(d *schema.ResourceData, meta interface{}, vmType typeOfVm) diag.Diagnostics {
	_, _, vdc, vapp, _, vm, err := getVmFromResource(d, meta, vmType)
	if err != nil {
		return diag.FromErr(err)
	}
	if d.Get("memory_hot_add_enabled").(bool) && d.HasChange("memory") {
		err = vm.ChangeMemory(int64(d.Get("memory").(int)))
		if err != nil {
			return diag.FromErr(err)
		}
	}

	if d.Get("cpu_hot_add_enabled").(bool) && d.HasChange("cpus") {
		err = vm.ChangeCPU(d.Get("cpus").(int), d.Get("cpu_cores").(int))
		if err != nil {
			return diag.FromErr(err)
		}
	}

	// * Primary NIC cannot be removed on a powered on VM
	if d.HasChange("network") && !isPrimaryNicRemoved(d) {
		networkConnectionSection, err := networksToConfig(d, vapp)
		if err != nil {
			return diag.Errorf("unable to setup network configuration for update: %s", err)
		}
		err = vm.UpdateNetworkConnectionSection(&networkConnectionSection)
		if err != nil {
			return diag.Errorf("unable to update network configuration: %s", err)
		}
	}

	err = createOrUpdateMetadata(d, vm, "metadata")
	if err != nil {
		return diag.FromErr(err)
	}

	err = addRemoveGuestProperties(d, vm)
	if err != nil {
		return diag.FromErr(err)
	}

	err = addRemoveExtraConfiguration(d, vm)
	if err != nil {
		return diag.Errorf("error setting extra configuration: %s", err)
	}

	// A placement policy change that needs a power cycle is applied with the other changes that need the VM powered off
	if !placementPolicyNeedsPowerCycle(d) {
		err = updateVmComputePolicies(d, vm)
		if err != nil {
			return diag.FromErr(err)
		}
	}

	storageProfileName := d.Get("storage_profile").(string)
	if d.HasChange("storage_profile") && storageProfileName != "" {
		storageProfile, err := vdc.FindStorageProfileReference(storageProfileName)
		if err != nil {
			return diag.Errorf("[vm update] error retrieving storage profile %s : %s", storageProfileName, err)
		}
		_, err = vm.UpdateStorageProfile(storageProfile.HREF)
		if err != nil {
			return diag.Errorf("error updating changing storage profile to %s: %s", storageProfileName, err)
		}
	}

	return nil
}

// placementPolicyNeedsPowerCycle returns true when the compute policy update of this update changes the
// placement policy of the VM, and 'power_cycle_on_placement_policy_change' asks to power off the VM for it
func placementPolicyNeedsPowerCycle(d *schema.ResourceData) bool {
	if !d.Get("power_cycle_on_placement_policy_change").(bool) {
		return false
	}
	_, placementId, update := computePolicyUpdate(d)
	oldPlacementId, _ := d.GetChange("placement_policy_id")
	return update && placementId != oldPlacementId.(string)
}

// computePolicyUpdate returns the sizing and placement policy IDs to set on the VM, and whether they need
// to be set because either of them changed
func computePolicyUpdate(d *schema.ResourceData) (string, string, bool) {
	sizingId, newSizingId := d.GetChange("sizing_policy_id")
	placementId, newPlacementId := d.GetChange("placement_policy_id")

	sizingPolicyChanged := d.HasChange("sizing_policy_id")
	placementPolicyChanged := d.HasChange("placement_policy_id")
	if !sizingPolicyChanged {
		// As sizing_policy_id is Computed+Optional, the only way to unset it should be to write `sizing_policy_id = ""`
		// in the HCL. However, when this is done, Terraform SDK (terraform-plugin-sdk v2.24.0) doesn't detect this change:
		// d.HasChange() returns false, d.GetChange returns both old values and d.Get returns old value,
		// hence `sizingPolicyChanged` will be always false.
		// We need to inspect the raw HCL to get the correct value.
		hclMap := d.GetRawConfig().AsValueMap()
		if hclValue, ok := hclMap["sizing_policy_id"]; ok && !hclValue.IsNull() && strings.TrimSpace(hclValue.AsString()) == "" {
			sizingId = ""
		}
	}
	if !placementPolicyChanged {
		// Same as above
		hclMap := d.GetRawConfig().AsValueMap()
		if hclValue, ok := hclMap["placement_policy_id"]; ok && !hclValue.IsNull() && strings.TrimSpace(hclValue.AsString()) == "" {
			placementId = ""
		}
	}

	if !sizingPolicyChanged && !placementPolicyChanged {
		return "", "", false
	}
	// This is done because we need to update both policies at the same time, as not populating one of them will make
	// that policy to be unassigned from the VM.
	// Therefore, we need to use the old value if the policy didn't change to preserve it, or update to the new if it changed.
	if placementPolicyChanged {
		placementId = newPlacementId
	}
	if sizingPolicyChanged {
		sizingId = newSizingId
	}
	return sizingId.(string), placementId.(string), true
}

// updateVmComputePolicies updates the sizing and placement policies of the VM when either of them changed
func updateVmComputePolicies(d *schema.ResourceData, vm *govcd.VM) error {
	sizingId, placementId, update := computePolicyUpdate(d)
	if !update {
		return nil
	}
	_, err := vm.UpdateComputePolicyV2(sizingId, placementId, "")
	if err != nil {
		return fmt.Errorf("error updating compute policy: %s", err)
	}
	return nil
}

// powerOnAfterFailedUpdate powers on a VM that an update powered off, when the update failed before it
// could power the VM on again and powerOnRequested is set. getStatus and powerOn are the status and power
// on operations of the VM. It keeps the diagnostics of the update and adds an error when the VM cannot be
// powered on.
func powerOnAfterFailedUpdate(vmName string, powerOnRequested bool, getStatus func() (string, error), powerOn func() error,
	diags diag.Diagnostics) diag.Diagnostics {
	if !powerOnRequested {
		return diags
	}
	status, err := getStatus()
	if err == nil && status == "POWERED_ON" {
		return diags
	}
	if err == nil {
		log.Printf("[DEBUG] Powering on VM %s after a failed update", vmName)
		err = powerOn()
	}
	if err != nil {
		return append(diags, diag.Errorf("VM %s was powered off for this update and could not be powered on again: %s",
			vmName, err)...)
	}
	return diags
}

func resourceVcdVAppVmUpdateExecute(d *schema.ResourceData, meta interface{}, executionType string, vmType typeOfVm, computePolicy *types.VdcComputePolicy) (result diag.Diagnostics) {
	diags := diag.Diagnostics{}
	log.Printf("[DEBUG] [VM update] started without lock")

	vcd, org, vdc, vapp, identifier, vm, err := getVmFromResource(d, meta, vmType)
	if err != nil {
		return diag.FromErr(err)
	}

	vmStatusBeforeUpdate, err := vm.GetStatus()
	if err != nil {
		return diag.Errorf("[VM update] error getting VM (%s) status before update: %s", identifier, err)
	}

	// Check if the user requested for forced customization of VM
	customizationNeeded := isForcedCustomization(d.Get("customization"))

	// Update guest customization if any of the customization related fields have changed
	if d.HasChanges("customization", "computer_name", "name") {
		log.Printf("[TRACE] VM %s customization has changes: customization(%t), computer_name(%t), name(%t)",
			vm.VM.Name, d.HasChange("customization"), d.HasChange("computer_name"), d.HasChange("name"))
		err = updateGuestCustomizationSetting(d, vm)
		if err != nil {
			return diag.Errorf("errors updating guest customization: %s", err)
		}

	}

	if d.HasChanges("memory_reservation", "memory_priority", "memory_shares", "memory_limit",
		"cpu_reservation", "cpu_priority", "cpu_limit", "cpu_shares") {
		err = updateAdvancedComputeSettings(d, vm)
		if err != nil {
			return diag.Errorf("[VM update] error advanced compute settings for standalone VM %s : %s", vm.VM.Name, err)
		}
	}

	memoryNeedsColdChange := false
	cpusNeedsColdChange := false
	networksNeedsColdChange := false
	if executionType == "update" {
		if !d.Get("memory_hot_add_enabled").(bool) && d.HasChange("memory") {
			memoryNeedsColdChange = true
		}
		if !d.Get("cpu_hot_add_enabled").(bool) && d.HasChange("cpus") {
			cpusNeedsColdChange = true
		}
		if d.HasChange("network") && isPrimaryNicRemoved(d) {
			networksNeedsColdChange = true
		}
	}
	if executionType == "create" && len(d.Get("network").([]interface{})) > 0 {
		networksNeedsColdChange = true
	}
	placementPolicyNeedsColdChange := executionType == "update" && placementPolicyNeedsPowerCycle(d)
	log.Printf("[TRACE] VM %s requires cold changes: memory(%t), cpu(%t), network(%t), placement policy(%t)", vm.VM.Name,
		memoryNeedsColdChange, cpusNeedsColdChange, networksNeedsColdChange, placementPolicyNeedsColdChange)

	// this represents fields which have to be changed in cold (with VM power off)
	if d.HasChanges("cpu_cores", "power_on", "disk", "expose_hardware_virtualization", "boot_image",
		"hardware_version", "os_type", "description", "cpu_hot_add_enabled",
		"memory_hot_add_enabled", "firmware", "boot_options.0.efi_secure_boot") || memoryNeedsColdChange || cpusNeedsColdChange ||
		networksNeedsColdChange || placementPolicyNeedsColdChange {

		log.Printf("[TRACE] VM %s has changes: memory(%t), cpus(%t), cpu_cores(%t),"+
			"power_on(%t), disk(%t), expose_hardware_virtualization(%t),"+
			" boot_image(%t), hardware_version(%t), os_type(%t), description(%t),"+
			"cpu_hot_add_enabled(%t), memory_hot_add_enabled(%t), firmware(%t),"+
			"efi_secure_boot(%t) network(%t)",
			vm.VM.Name, d.HasChange("memory"), d.HasChange("cpus"), d.HasChange("cpu_cores"),
			d.HasChange("power_on"), d.HasChange("disk"), d.HasChange("expose_hardware_virtualization"),
			d.HasChange("boot_image"), d.HasChange("hardware_version"), d.HasChange("os_type"),
			d.HasChange("description"), d.HasChange("cpu_hot_add_enabled"),
			d.HasChange("memory_hot_add_enabled"), d.HasChange("firmware"),
			d.HasChange("boot_options.0.efi_secure_boot"), d.HasChange("network"))

		if vmStatusBeforeUpdate != "POWERED_OFF" {
			if d.Get("prevent_update_power_off").(bool) && executionType == "update" {
				return diag.Errorf("update stopped: VM needs to power off to change properties, but `prevent_update_power_off` is `true`")
			}
			log.Printf("[DEBUG] Un-deploying VM %s for offline update. Previous state %s",
				vm.VM.Name, vmStatusBeforeUpdate)
			task, err := vm.Undeploy()
			if err != nil {
				return diag.Errorf("error triggering undeploy for VM %s: %s", vm.VM.Name, err)
			}
			err = task.WaitTaskCompletion()
			if err != nil {
				return diag.Errorf("error waiting for undeploy task for VM %s: %s", vm.VM.Name, err)
			}
			if placementPolicyNeedsColdChange && vmStatusBeforeUpdate == "POWERED_ON" {
				// The VM was only powered off because power_cycle_on_placement_policy_change asked for it. When a
				// later step fails, power it on again instead of leaving it off. Later steps reassign 'vm', leave it
				// nil or empty it when they fail, so retrieve the VM again by its HREF.
				vmHref, vmName := vm.VM.HREF, vm.VM.Name
				defer func() {
					if result.HasError() {
						var vmToPowerOn *govcd.VM
						getStatus := func() (string, error) {
							var err error
							vmToPowerOn, err = vcd.Client.GetVMByHref(vmHref)
							if err != nil {
								return "", err
							}
							return vmToPowerOn.GetStatus()
						}
						powerOn := func() error {
							task, err := vmToPowerOn.PowerOn()
							if err != nil {
								return err
							}
							return task.WaitTaskCompletion()
						}
						result = powerOnAfterFailedUpdate(vmName, d.Get("power_on").(bool), getStatus, powerOn, result)
					}
				}()
			}
		}

		if placementPolicyNeedsColdChange {
			err = updateVmComputePolicies(d, vm)
			if err != nil {
				return diag.FromErr(err)
			}
		}

		// detaching independent disks - only possible when VM power off
		if d.HasChange("disk") {
			err = attachDetachIndependentDisks(d, *vm, vdc)
			if err != nil {
				errAttachedDisk := updateStateOfAttachedIndependentDisks(d, *vm)
				if errAttachedDisk != nil {
					dSet(d, "disk", nil)
					return diag.Errorf("error reading attached disks : %s and internal error : %s", errAttachedDisk, err)
				}
				return diag.Errorf("error attaching-detaching  disks when updating resource : %s", err)
			}
		}

		if memoryNeedsColdChange || executionType == "create" {
			memory, isMemorySet := d.GetOk("memory")
			isMemoryComingFromSizingPolicy := computePolicy != nil && (computePolicy.Memory != nil && !isMemorySet)
			if isMemoryComingFromSizingPolicy && isMemorySet {
				logForScreen("vcd_vapp_vm", fmt.Sprintf("WARNING: sizing policy is specifying a memory of %d that won't be overriden by `memory` attribute", *computePolicy.Memory))
			}

			if !isMemoryComingFromSizingPolicy {
				err = vm.ChangeMemory(int64(memory.(int)))
				if err != nil {
					return diag.FromErr(err)
				}
			}
		}

		if d.HasChange("cpu_cores") {
			err = vm.ChangeCPU(d.Get("cpus").(int), d.Get("cpu_cores").(int))
			if err != nil {
				return diag.FromErr(err)
			}
		}

		if cpusNeedsColdChange || (executionType == "create") {
			cpus, isCpusSet := d.GetOk("cpus")
			cpuCores, isCpuCoresSet := d.GetOk("cpu_cores")
			isCpuComingFromSizingPolicy := computePolicy != nil && ((computePolicy.CPUCount != nil && !isCpusSet) || (computePolicy.CoresPerSocket != nil && !isCpuCoresSet))
			if isCpuComingFromSizingPolicy && isCpusSet {
				logForScreen("vcd_vapp_vm", fmt.Sprintf("WARNING: sizing policy is specifying CPU count of %d that won't be overriden by `cpus` attribute", *computePolicy.CPUCount))
			}
			if isCpuComingFromSizingPolicy && isCpuCoresSet {
				logForScreen("vcd_vapp_vm", fmt.Sprintf("WARNING: sizing policy is specifying %d CPU cores that won't be overriden by `cpu_cores` attribute", *computePolicy.CoresPerSocket))
			}

			if !isCpuComingFromSizingPolicy {
				err = vm.ChangeCPU(cpus.(int), cpuCores.(int))
				if err != nil {
					return diag.FromErr(err)
				}
			}
		}

		if networksNeedsColdChange {
			networkConnectionSection, err := networksToConfig(d, vapp)
			if err != nil {
				return diag.Errorf("unable to setup network configuration for update: %s", err)
			}
			err = vm.UpdateNetworkConnectionSection(&networkConnectionSection)
			if err != nil {
				return diag.Errorf("unable to update network configuration: %s", err)
			}
		}

		if d.HasChange("expose_hardware_virtualization") {

			task, err := vm.ToggleHardwareVirtualization(d.Get("expose_hardware_virtualization").(bool))
			if err != nil {
				return diag.Errorf("error changing hardware assisted virtualization: %s", err)
			}

			err = task.WaitTaskCompletion()
			if err != nil {
				return diag.FromErr(err)
			}
		}

		// updating fields of VM spec section
		if d.HasChange("hardware_version") || d.HasChange("os_type") || d.HasChange("description") || d.HasChange("firmware") {
			vmSpecSection := vm.VM.VmSpecSection
			description := vm.VM.Description
			if d.HasChange("hardware_version") {
				vmSpecSection.HardwareVersion = &types.HardwareVersion{Value: d.Get("hardware_version").(string)}
			}
			if d.HasChange("os_type") {
				vmSpecSection.OsType = d.Get("os_type").(string)
			}
			if d.HasChange("description") {
				description = d.Get("description").(string)
			}
			if d.HasChange("firmware") {
				firmware := d.Get("firmware").(string)

				hw, err := vdc.GetHardwareVersion(d.Get("hardware_version").(string))
				if err != nil {
					return diag.Errorf("error getting hardware version: %s", err)
				}

				os, err := vdc.FindOsFromId(hw, d.Get("os_type").(string))
				if err != nil {
					return diag.Errorf("error finding given OS type in the provided hardware version: %s", err)
				}

				if !contains(os.SupportedFirmware, firmware) {
					return diag.Errorf("the OS type doesn't support provided firmware")
				}

				// Additional check needs to be made in a scenario where EFI secure boot is
				// disabled and firmware is set to 'bios' during update, as there would be a misconfiguration error
				// because EFI secure boot can't be enabled when firmware is not efi and we can't do two things at once
				efiSecureBoot, _ := d.GetOk("boot_options.0.efi_secure_boot")
				if firmware != "efi" && efiSecureBoot.(bool) {
					return diag.Errorf("error: EFI secure boot can only be enabled with firmware set to 'efi'")
				}
				if firmware != "efi" && !efiSecureBoot.(bool) {
					efiSecureBootOptions := &types.BootOptions{
						EfiSecureBootEnabled: addrOf(efiSecureBoot.(bool)),
					}
					vm, err = vm.UpdateBootOptions(efiSecureBootOptions)
					if err != nil {
						return diag.Errorf("error changing VM boot options: %s", err)
					}

					err = vm.Refresh()
					if err != nil {
						return diag.Errorf("error refreshing VM: %s", err)
					}
				}

				vmSpecSection.Firmware = firmware
			}

			vm, err = vm.UpdateVmSpecSection(vmSpecSection, description)
			if err != nil {
				return diag.Errorf("error changing VM spec section: %s", err)
			}
		}

		if d.HasChange("cpu_hot_add_enabled") || d.HasChange("memory_hot_add_enabled") {
			_, err := vm.UpdateVmCpuAndMemoryHotAdd(d.Get("cpu_hot_add_enabled").(bool), d.Get("memory_hot_add_enabled").(bool))
			if err != nil {
				return diag.Errorf("error changing VM capabilities: %s", err)
			}
		}

		// we detach boot image if it's value change to empty.
		bootImage := d.Get("boot_image")
		if d.HasChange("boot_image") && bootImage.(string) == "" {
			previousBootImageValue, _ := d.GetChange("boot_image")
			previousCatalogName, _ := d.GetChange("catalog_name")
			catalog, err := org.GetCatalogByName(previousCatalogName.(string), false)
			if err != nil {
				return diag.Errorf("[VM Update] error finding catalog %s: %s", previousCatalogName, err)
			}
			result, err := catalog.GetMediaByName(previousBootImageValue.(string), false)
			if err != nil {
				return diag.Errorf("[VM Update] error getting boot image %s : %s", previousBootImageValue, err)
			}

			task, err := vm.HandleEjectMedia(org, previousCatalogName.(string), result.Media.Name)
			if err != nil {
				return diag.Errorf("error: %#v", err)
			}

			err = task.WaitTaskCompletion(true)
			if err != nil {
				return diag.Errorf("error: %#v", err)
			}
		}
	}

	if d.HasChange("boot_options.0") {
		bootOptions := &types.BootOptions{}

		bootOptions.BootDelay = addrOf(d.Get("boot_options.0.boot_delay").(int))
		bootOptions.BootRetryDelay = addrOf(d.Get("boot_options.0.boot_retry_delay").(int))
		bootOptions.BootRetryEnabled = addrOf(d.Get("boot_options.0.boot_retry_enabled").(bool))
		bootOptions.EnterBiosSetup = addrOf(d.Get("boot_options.0.enter_bios_setup_on_next_boot").(bool))
		bootOptions.EfiSecureBootEnabled = addrOf(d.Get("boot_options.0.efi_secure_boot").(bool))
		// This if condition is needed, because Terraform schema provides
		// zero values for the type e.g 0 for TypeInt, false for TypeBool
		// when using d.Get, and when using d.GetOk, if the value is set
		// to the zero value, the 'ok' variable is set to false which can cause
		// not applying configuration in case e.g BootRetryDelay is changed 20 -> 0
		if vcd.Client.APIVCDMaxVersionIs("<37.1") {
			if bootOptions.BootRetryEnabled == addrOf(false) {
				bootOptions.BootRetryEnabled = nil
			}
			if bootOptions.EfiSecureBootEnabled == addrOf(false) {
				bootOptions.EfiSecureBootEnabled = nil
			}
			if bootOptions.BootRetryDelay == addrOf(0) {
				bootOptions.BootRetryDelay = nil
			}
		}

		vm, err = vm.UpdateBootOptions(bootOptions)
		util.Logger.Printf("[DEBUG] %v", bootOptions)
		if err != nil {
			return diag.Errorf("error changing VM boot options: %s", err)
		}
	}

	// Update the security tags
	if d.HasChange("security_tags") {
		err = createOrUpdateVmSecurityTags(d, vm)
		if err != nil {
			return diag.Errorf("[VM Update] error updating security tags for VM %s : %s", vm.VM.Name, err)
		}
	}

	// If the VM was powered off during update but it has to be powered on
	if d.Get("power_on").(bool) {
		vmStatus, err := vm.GetStatus()
		if err != nil {
			return diag.Errorf("error getting VM status before ensuring it is powered on: %s", err)
		}

		if d.Get("boot_options.0.enter_bios_setup_on_next_boot").(bool) {
			diags = append(diags, diag.Diagnostic{
				Severity: diag.Warning,
				Summary: fmt.Sprintf("%s: After VM Powers on, the enter_bios_setup_on_next_boot flag will be set"+
					"back to false.", vm.VM.Name),
			})
		}

		// Simply power on if customization is not requested
		if !customizationNeeded && vmStatus != "POWERED_ON" {
			log.Printf("[DEBUG] Powering on VM %s after update. Previous state %s", vm.VM.Name, vmStatus)
			task, err := vm.PowerOn()
			if err != nil {
				return diag.Errorf("error powering on: %s", err)
			}
			err = task.WaitTaskCompletion()
			if err != nil {
				return diag.Errorf(errorCompletingTask, err)
			}

		}

		// When customization is requested VM must be un-deployed before starting it
		if customizationNeeded {
			log.Printf("[TRACE] forced customization for VM %s was requested. Current state %s",
				vm.VM.Name, vmStatus)

			if vmStatus != "POWERED_OFF" {
				log.Printf("[TRACE] VM %s is in state %s. Un-deploying", vm.VM.Name, vmStatus)
				task, err := vm.Undeploy()
				if err != nil {
					return diag.Errorf("error triggering undeploy for VM %s: %s", vm.VM.Name, err)
				}
				err = task.WaitTaskCompletion()
				if err != nil {
					return diag.Errorf("error waiting for undeploy task for VM %s: %s", vm.VM.Name, err)
				}
			}

			log.Printf("[TRACE] Powering on VM %s with forced customization", vm.VM.Name)
			err = vm.PowerOnAndForceCustomization()
			if err != nil {
				return diag.Errorf("failed powering on with customization: %s", err)
			}
		}

	}

	log.Printf("[DEBUG] [VM update] finished")
	if len(diags) != 0 {
		return append(diags, genericVcdVmRead(d, meta, "update")...)
	}
	return genericVcdVmRead(d, meta, "update")
}

func resourceVcdVAppVmRead(_ context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	return genericVcdVmRead(d, meta, "resource")
}

func genericVcdVmRead(d *schema.ResourceData, meta interface{}, origin string) diag.Diagnostics {
	var diags diag.Diagnostics
	log.Printf("[DEBUG] [VM read] started with origin %s", origin)
	vcdClient := meta.(*VCDClient)

	_, vdc, err := vcdClient.GetOrgAndVdcFromResource(d)
	if err != nil {
		return diag.Errorf("[VM read]"+errorRetrievingOrgAndVdc, err)
	}

	isStandalone := false
	setVmType, ok := d.GetOk("vm_type")
	if ok {
		isStandalone = setVmType.(string) == string(standaloneVmType)
	}
	var vapp *govcd.VApp
	var vm *govcd.VM
	identifier := d.Id()
	if identifier == "" {
		identifier = d.Get("name").(string)
	}
	if identifier == "" {
		return diag.Errorf("[VM read] neither name or ID were set for this VM")
	}
	vappName := d.Get("vapp_name").(string)
	if vappName == "" {
		vm, err = vdc.QueryVmById(identifier)
		if govcd.IsNotFound(err) {
			vmByName, listStr, errByName := getVmByName(vcdClient, vdc, identifier)
			if errByName != nil && listStr != "" {
				return diag.Errorf("[VM read] error retrieving VM %s by name: %s\n%s\n%s", identifier, errByName, listStr, err)
			}
			vm = vmByName
			err = errByName
		}
	} else {
		vapp, err = vdc.GetVAppByName(vappName, false)
		if err != nil {
			additionalMessage := ""
			if isStandalone {
				additionalMessage = fmt.Sprintf("\nAdding a vApp name to a standalone VM is not allowed." +
					"Please use 'vcd_vapp_vm' resource to specify vApp")
				dSet(d, "vapp_name", "")
			}
			if govcd.IsNotFound(err) {
				log.Printf("[VM read] error finding vApp '%s': %s%s. Removing it from state.", vappName, err, additionalMessage)
				d.SetId("")
				return nil
			}
			return diag.Errorf("[VM read] error finding vApp '%s': %s%s", vappName, err, additionalMessage)
		}
		vm, err = vapp.GetVMByNameOrId(identifier, false)
	}
	if err != nil {
		// Only remove the VM from state when it is confirmed to be gone. Any other error (e.g. a 503
		// from VCD) must be returned, otherwise an existing VM would be dropped from state
		if origin == "resource" && govcd.ContainsNotFound(err) {
			log.Printf("[DEBUG] Unable to find VM. Removing from tfstate")
			d.SetId("")
			return nil
		}
		return diag.Errorf("[VM read] error getting VM %s : %s", identifier, err)
	}
	if vapp == nil {
		vapp, err = vm.GetParentVApp()
		if err != nil {
			return diag.Errorf("[VM read] error retrieving parent vApp for VM %s: %s", vm.VM.Name, err)
		}
	}

	var computedVmType string
	if vapp.VApp.IsAutoNature {
		computedVmType = string(standaloneVmType)
	} else {
		computedVmType = string(vappVmType)
	}
	// org, vdc, and vapp_name are already implicitly set
	dSet(d, "name", vm.VM.Name)
	dSet(d, "vapp_name", vapp.VApp.Name)
	dSet(d, "vapp_id", vapp.VApp.ID)
	dSet(d, "description", vm.VM.Description)
	d.SetId(vm.VM.ID)
	dSet(d, "vm_type", computedVmType)

	networks, err := readNetworks(d, *vm, *vapp, vdc, origin == "resource")
	if err != nil {
		return diag.Errorf("[VM read] failed reading network details: %s", err)
	}

	err = d.Set("network", networks)
	if err != nil {
		return diag.FromErr(err)
	}

	dSet(d, "href", vm.VM.HREF)
	dSet(d, "expose_hardware_virtualization", vm.VM.NestedHypervisorEnabled)
	dSet(d, "cpu_hot_add_enabled", vm.VM.VMCapabilities.CPUHotAddEnabled)
	dSet(d, "memory_hot_add_enabled", vm.VM.VMCapabilities.MemoryHotAddEnabled)

	if vm.VM.VmSpecSection != nil {
		if vm.VM.VmSpecSection.MemoryResourceMb != nil {
			dSet(d, "memory", vm.VM.VmSpecSection.MemoryResourceMb.Configured)
			dSet(d, "memory_priority", vm.VM.VmSpecSection.MemoryResourceMb.SharesLevel)
			if vm.VM.VmSpecSection.MemoryResourceMb.Reservation != nil {
				dSet(d, "memory_reservation", vm.VM.VmSpecSection.MemoryResourceMb.Reservation)
			}
			if vm.VM.VmSpecSection.MemoryResourceMb.Limit != nil {
				dSet(d, "memory_limit", vm.VM.VmSpecSection.MemoryResourceMb.Limit)
			}
			if vm.VM.VmSpecSection.MemoryResourceMb.Shares != nil {
				dSet(d, "memory_shares", vm.VM.VmSpecSection.MemoryResourceMb.Shares)
			}
		}
		dSet(d, "cpus", vm.VM.VmSpecSection.NumCpus)
		dSet(d, "cpu_cores", vm.VM.VmSpecSection.NumCoresPerSocket)
		if vm.VM.VmSpecSection.CpuResourceMhz != nil {
			if vm.VM.VmSpecSection.CpuResourceMhz.Reservation != nil {
				dSet(d, "cpu_reservation", vm.VM.VmSpecSection.CpuResourceMhz.Reservation)
			}
			if vm.VM.VmSpecSection.CpuResourceMhz.Limit != nil {
				dSet(d, "cpu_limit", vm.VM.VmSpecSection.CpuResourceMhz.Limit)
			}
			if vm.VM.VmSpecSection.CpuResourceMhz.Shares != nil {
				dSet(d, "cpu_shares", vm.VM.VmSpecSection.CpuResourceMhz.Shares)
			}
			dSet(d, "cpu_priority", vm.VM.VmSpecSection.CpuResourceMhz.SharesLevel)
		}

		if vm.VM.VmSpecSection.HardwareVersion != nil {
			dSet(d, "hardware_version", vm.VM.VmSpecSection.HardwareVersion.Value)
		}
		if vm.VM.VmSpecSection.OsType != "" {
			dSet(d, "os_type", vm.VM.VmSpecSection.OsType)
		}

		dSet(d, "firmware", vm.VM.VmSpecSection.Firmware)
	}

	bootOptions := vm.VM.BootOptions
	if bootOptions != nil {
		bootOptionsBlock := make([]interface{}, 1)
		bootOptionsBlockAttributes := make(map[string]interface{})
		bootOptionsBlockAttributes["efi_secure_boot"] = bootOptions.EfiSecureBootEnabled
		bootOptionsBlockAttributes["boot_delay"] = bootOptions.BootDelay
		bootOptionsBlockAttributes["boot_retry_delay"] = bootOptions.BootRetryDelay
		bootOptionsBlockAttributes["boot_retry_enabled"] = bootOptions.BootRetryEnabled
		bootOptionsBlockAttributes["enter_bios_setup_on_next_boot"] = bootOptions.EnterBiosSetup

		bootOptionsBlock[0] = bootOptionsBlockAttributes

		err = d.Set("boot_options", bootOptionsBlock)
		if err != nil {
			return diag.Errorf("[VM read] unable to set boot options: %s", err)
		}
	}

	if vm.VM.StorageProfile != nil {
		dSet(d, "storage_profile", vm.VM.StorageProfile.Name)
	}

	// update guest properties
	guestProperties, err := vm.GetProductSectionList()
	if err != nil {
		return diag.Errorf("[VM read] unable to read guest properties: %s", err)
	}

	err = setGuestProperties(d, guestProperties)
	if err != nil {
		return diag.Errorf("[VM read] unable to set guest properties in state: %s", err)
	}

	err = updateStateOfInternalDisks(d, *vm)
	if err != nil {
		dSet(d, "internal_disk", nil)
		return diag.Errorf("[VM read] error reading internal disks : %s", err)
	}

	err = updateStateOfAttachedIndependentDisks(d, *vm)
	if err != nil {
		dSet(d, "disk", nil)
		return diag.Errorf("[VM read] error reading attached disks : %s", err)
	}

	if err := setGuestCustomizationData(d, vm); err != nil {
		return diag.Errorf("error storing customization block: %s", err)
	}

	if err := setExtraCustomizationData(d, vm); err != nil {
		return diag.Errorf("error storing extra customization block: %s", err)
	}

	if vm.VM.ComputePolicy != nil {
		dSet(d, "sizing_policy_id", "")
		if vm.VM.ComputePolicy.VmSizingPolicy != nil {
			dSet(d, "sizing_policy_id", vm.VM.ComputePolicy.VmSizingPolicy.ID)
		}
		dSet(d, "placement_policy_id", "")
		if vm.VM.ComputePolicy.VmPlacementPolicy != nil {
			dSet(d, "placement_policy_id", vm.VM.ComputePolicy.VmPlacementPolicy.ID)
		}
	}

	entitySecurityTags, err := vm.GetVMSecurityTags()
	if err != nil {
		return diag.Errorf("[VM read] unable to read VM security tags: %s", err)
	}
	dSet(d, "security_tags", convertStringsToTypeSet(entitySecurityTags.Tags))

	statusText, err := vm.GetStatus()
	if err != nil {
		statusText = vAppUnknownStatus
	}
	dSet(d, "status", vm.VM.Status)
	dSet(d, "status_text", statusText)

	diags = append(diags, updateMetadataInStateDeprecated(d, vcdClient, "vcd_vapp_vm", vm)...)
	if diags != nil && diags.HasError() {
		return diags
	}

	log.Printf("[DEBUG] [VM read] finished with origin %s", origin)
	// This must be checked at the end as updateMetadataInStateDeprecated can throw Warning diagnostics
	if len(diags) > 0 {
		return diags
	}

	return nil
}

func resourceVcdVAppVmDelete(_ context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	log.Printf("[DEBUG] [VM delete] started")

	vcdClient := meta.(*VCDClient)

	vcdClient.lockParentVapp(d)
	defer vcdClient.unLockParentVapp(d)

	_, vdc, err := vcdClient.GetOrgAndVdcFromResource(d)
	if err != nil {
		return diag.Errorf(errorRetrievingOrgAndVdc, err)
	}

	vappName := d.Get("vapp_name").(string)
	vapp, err := vdc.GetVAppByName(vappName, false)

	if err != nil {
		return diag.Errorf("[VM delete] error finding vApp '%s': %s", vappName, err)
	}

	identifier := d.Id()
	if identifier == "" {
		identifier = d.Get("name").(string)
	}
	if identifier == "" {
		return diag.Errorf("[VM delete] neither ID or name provided")
	}
	vm, err := vapp.GetVMByNameOrId(identifier, false)

	if err != nil {
		return diag.Errorf("[VM delete] error getting VM %s : %s", identifier, err)
	}

	// If it is a standalone VM, we remove it in one go
	if vapp.VApp.IsAutoNature {
		err = vm.Delete()
		if err != nil {
			return diag.FromErr(err)
		}
		return nil
	}
	util.Logger.Printf("[VM delete] vApp before deletion %# v", pretty.Formatter(vapp.VApp))
	util.Logger.Printf("[VM delete] VM before deletion %# v", pretty.Formatter(vm.VM))
	deployed, err := vm.IsDeployed()
	if err != nil {
		return diag.Errorf("error getting VM deploy status: %s", err)
	}

	log.Printf("[TRACE] VM deploy Status: %t", deployed)
	if deployed {
		log.Printf("[TRACE] Undeploying VM: %s", vm.VM.Name)
		task, err := vm.Undeploy()
		if err != nil {
			return diag.Errorf("error Undeploying: %s", err)
		}

		err = task.WaitTaskCompletion()
		if err != nil {
			return diag.Errorf("error Undeploying VM: %s", err)
		}
	}

	// to avoid race condition for independent disks is attached or not - detach before removing vm
	existingDisks := getVmIndependentDisks(*vm)

	for _, existingDiskHref := range existingDisks {
		disk, err := vdc.GetDiskByHref(existingDiskHref)
		if err != nil {
			return diag.Errorf("did not find disk `%s`: %s", existingDiskHref, err)
		}

		attachParams := &types.DiskAttachOrDetachParams{Disk: &types.Reference{HREF: disk.Disk.HREF}}
		task, err := vm.DetachDisk(attachParams)
		if err != nil {
			return diag.Errorf("error detaching disk `%s`: %s", existingDiskHref, err)
		}
		err = task.WaitTaskCompletion()
		if err != nil {
			return diag.Errorf("error waiting detaching disk task to finish`%s`: %s", existingDiskHref, err)
		}
	}

	log.Printf("[TRACE] Removing VM: %s", vm.VM.Name)
	err = vapp.RemoveVM(*vm)
	if err != nil {
		return diag.Errorf("error deleting: %s", err)
	}
	log.Printf("[DEBUG] [VM delete] finished")
	return nil
}

// resourceVcdVappVmImport is responsible for importing the resource.
// The following steps happen as part of import
// 1. The user supplies `terraform import _resource_name_ _the_id_string_` command
// 2. `_the_id_string_` contains a dot formatted path to resource as in the example below
// 3. The functions splits the dot-formatted path and tries to lookup the object
// 4. If the lookup succeeds it sets the ID field for `_resource_name_` resource in statefile
// (the resource must be already defined in .tf config otherwise `terraform import` will complain)
// 5. `terraform refresh` is being implicitly launched. The Read method looks up all other fields
// based on the known ID of object.
//
// Example resource name (_resource_name_): vcd_vapp_vm.VM_name
// Example import path for VM within vApp (_the_id_string_): org-name.vdc-name.vapp-name.vm-name
// Example import path for standalone VM (_the_id_string_): org-name.vdc-name.vm-name
// or
// Example import path for standalone VM (_the_id_string_): org-name.vdc-name.vm-ID
//
// The VM identifier can be either the VM name or its ID
// If we are dealing with standalone VMs, the name can retrieve duplicates. When that happens, the import fails
// and a list of VM information (ID, guest OS, network, IP) is returned
func resourceVcdVappVmImport(_ context.Context, d *schema.ResourceData, meta interface{}) ([]*schema.ResourceData, error) {
	resourceURI := strings.Split(d.Id(), ImportSeparator)
	vcdClient := meta.(*VCDClient)

	var vapp *govcd.VApp
	var vm *govcd.VM
	var orgName string
	var vdcName string
	var vappName string
	var vmIdentifier string
	standaloneVm := false

	// With three arguments, we expect a standalone VM
	if len(resourceURI) == 3 {
		// standalone VM
		orgName, vdcName, vmIdentifier = resourceURI[0], resourceURI[1], resourceURI[2]
		standaloneVm = true
	} else {
		// With 4 arguments, it's a VM within a vApp
		if len(resourceURI) != 4 {
			return nil, fmt.Errorf("[VM import] resource name must be specified as org-name.vdc-name.vapp-name.vm-name-or-ID")
		}
		orgName, vdcName, vappName, vmIdentifier = resourceURI[0], resourceURI[1], resourceURI[2], resourceURI[3]
	}

	isUuid := extractUuid(vmIdentifier) != ""
	_, vdc, err := vcdClient.GetOrgAndVdc(orgName, vdcName)
	if err != nil {
		return nil, fmt.Errorf("[VM import] unable to find VDC %s: %s ", vdcName, err)
	}

	if standaloneVm {
		if isUuid {
			vm, err = vdc.QueryVmById(vmIdentifier)
			if err != nil {
				return nil, fmt.Errorf("[VM import] error retrieving VM %s by ID: %s", vmIdentifier, err)
			}
		} else {
			vmByName, listStr, err := getVmByName(vcdClient, vdc, vmIdentifier)
			if err != nil {
				return nil, fmt.Errorf("[VM import] error retrieving VM %s by name: %s\n%s", vmIdentifier, err, listStr)
			}
			vm = vmByName
		}

	} else {
		vapp, err = vdc.GetVAppByName(vappName, false)
		if err != nil {
			return nil, fmt.Errorf("[VM import] error retrieving vApp %s: %s", vappName, err)
		}
		vm, err = vapp.GetVMByNameOrId(vmIdentifier, false)
		if err != nil {
			return nil, fmt.Errorf("[VM import] error retrieving VM %s: %s", vmIdentifier, err)
		}
	}

	dSet(d, "name", vmIdentifier)
	dSet(d, "org", orgName)
	dSet(d, "vdc", vdcName)
	dSet(d, "vapp_name", vappName)
	// Set defaults value for fields that can't be recovered from VCD
	dSet(d, "vapp_template_id", defaultImportedValue)
	dSet(d, "catalog_name", defaultImportedValue)
	dSet(d, "template_name", defaultImportedValue)
	dSet(d, "accept_all_eulas", true)
	dSet(d, "prevent_update_power_off", d.Get("prevent_update_power_off"))
	dSet(d, "power_cycle_on_placement_policy_change", d.Get("power_cycle_on_placement_policy_change"))
	dSet(d, "power_on", d.Get("power_on"))
	dSet(d, "consolidate_disks_on_create", d.Get("consolidate_disks_on_create"))
	dSet(d, "imported", true)
	d.SetId(vm.VM.ID)
	return []*schema.ResourceData{d}, nil
}
