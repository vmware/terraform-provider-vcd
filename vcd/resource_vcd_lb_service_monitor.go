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

func resourceVcdLbServiceMonitor() *schema.Resource {
	return &schema.Resource{
		CreateContext: resourceVcdLbServiceMonitorCreate,
		ReadContext:   resourceVcdLbServiceMonitorRead,
		UpdateContext: resourceVcdLbServiceMonitorUpdate,
		DeleteContext: resourceVcdLbServiceMonitorDelete,
		Importer: &schema.ResourceImporter{
			StateContext: resourceVcdLbServiceMonitorImport,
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
				Description: "Edge gateway name in which the LB Service Monitor is located",
			},
			"name": {
				Type:        schema.TypeString,
				Required:    true,
				Description: "Unique LB Service Monitor name",
			},
			"interval": {
				Type:        schema.TypeInt,
				Default:     10,
				Optional:    true,
				Description: "Interval in seconds at which a server is to be monitored (defaults to 10)",
			},
			"timeout": {
				Type:        schema.TypeInt,
				Default:     15,
				Optional:    true,
				Description: "Maximum time in seconds within which a response from the server must be received  (defaults to 15)",
			},
			"max_retries": {
				Type:        schema.TypeInt,
				Default:     3,
				Optional:    true,
				Description: "Number of times the specified monitoring Method must fail sequentially before the server is declared down  (defaults to 3)",
			},
			"type": {
				Type:         schema.TypeString,
				Required:     true,
				Description:  "Way in which you want to send the health check request to the server. One of http, https, tcp, icmp, or udp",
				ValidateFunc: validateCase("lower"),
			},
			"expected": {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "String that the monitor expects to match in the status line of the http or https response (for example, HTTP/1.1)",
			},
			"method": {
				Type:         schema.TypeString,
				Optional:     true,
				Description:  "Method to be used to detect server status. One of OPTIONS, GET, HEAD, POST, PUT, DELETE, TRACE, or CONNECT",
				ValidateFunc: validateCase("upper"),
			},
			"url": {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "URL to be used in the server status request",
			},
			"send": {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Data to be sent",
			},
			"receive": {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "String to be matched in the response content",
			},
			"extension": {
				Type:        schema.TypeMap,
				Optional:    true,
				Description: "Advanced monitor parameters as key=value pairs",
			},
		},
	}
}

func resourceVcdLbServiceMonitorCreate(ctx context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	vcdClient := meta.(*VCDClient)
	vcdClient.lockParentEdgeGtw(d)
	defer vcdClient.unLockParentEdgeGtw(d)

	edgeGateway, err := vcdClient.GetEdgeGatewayFromResource(d, "edge_gateway")
	if err != nil {
		return diag.Errorf(errorUnableToFindEdgeGateway, err)
	}

	lbMonitor, err := getLBMonitorType(d)
	if err != nil {
		return diag.Errorf("unable to create load balancer service monitor type: %s", err)
	}

	createdMonitor, err := edgeGateway.CreateLbServiceMonitor(lbMonitor)
	if err != nil {
		return diag.Errorf("error creating new load balancer service monitor: %s", err)
	}

	d.SetId(createdMonitor.ID)
	return readAfterWrite(ctx, d, meta, resourceVcdLbServiceMonitorRead, "load balancer service monitor")
}

func resourceVcdLbServiceMonitorRead(_ context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	vcdClient := meta.(*VCDClient)

	edgeGateway, err := vcdClient.GetEdgeGatewayFromResource(d, "edge_gateway")
	if err != nil {
		return diag.Errorf(errorUnableToFindEdgeGateway, err)
	}

	readLBMonitor, err := edgeGateway.GetLbServiceMonitorById(d.Id())
	if govcd.ContainsNotFound(err) {
		log.Printf("[INFO] unable to find load balancer service monitor with ID %s: %s. Removing from state", d.Id(), err)
		d.SetId("")
		return nil
	}
	if err != nil {
		return diag.Errorf("unable to find load balancer service monitor with ID %s: %s", d.Id(), err)
	}

	return diag.FromErr(setLBMonitorData(d, readLBMonitor))
}

func resourceVcdLbServiceMonitorUpdate(_ context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	vcdClient := meta.(*VCDClient)
	vcdClient.lockParentEdgeGtw(d)
	defer vcdClient.unLockParentEdgeGtw(d)

	edgeGateway, err := vcdClient.GetEdgeGatewayFromResource(d, "edge_gateway")
	if err != nil {
		return diag.Errorf(errorUnableToFindEdgeGateway, err)
	}

	updateLBMonitorConfig, err := getLBMonitorType(d)
	if err != nil {
		return diag.Errorf("could not create service monitor type for update: %s", err)
	}
	updateLBMonitorConfig.ID = d.Id() // We already know an ID for update and it allows to change name

	updatedLBMonitor, err := edgeGateway.UpdateLbServiceMonitor(updateLBMonitorConfig)
	if err != nil {
		return diag.Errorf("unable to update load balancer service monitor with ID %s: %s", d.Id(), err)
	}

	return diag.FromErr(setLBMonitorData(d, updatedLBMonitor))
}

func resourceVcdLbServiceMonitorDelete(_ context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	vcdClient := meta.(*VCDClient)
	vcdClient.lockParentEdgeGtw(d)
	defer vcdClient.unLockParentEdgeGtw(d)

	edgeGateway, err := vcdClient.GetEdgeGatewayFromResource(d, "edge_gateway")
	if err != nil {
		return diag.Errorf(errorUnableToFindEdgeGateway, err)
	}

	err = edgeGateway.DeleteLbServiceMonitorById(d.Id())
	if err != nil {
		return diag.Errorf("error deleting load balancer service monitor: %s", err)
	}

	d.SetId("")
	return nil
}

// resourceVcdLbServiceMonitorImport is responsible for importing the resource.
// The d.ID() field as being passed from `terraform import _resource_name_ _the_id_string_ requires
// a name based dot-formatted path to the object to lookup the object and sets the id of object.
// `terraform import` automatically performs `refresh` operation which loads up all other fields.
//
// Example import path (id): org.vdc.edge-gw.lb-service-monitor
// Note: the separator can be changed using Provider.import_separator or variable VCD_IMPORT_SEPARATOR
func resourceVcdLbServiceMonitorImport(_ context.Context, d *schema.ResourceData, meta interface{}) ([]*schema.ResourceData, error) {

	resourceURI := strings.Split(d.Id(), ImportSeparator)
	if len(resourceURI) != 4 {
		return nil, fmt.Errorf("resource name must be specified as org.vdc.edge-gw.lb-service-monitor")
	}
	orgName, vdcName, edgeName, monitorName := resourceURI[0], resourceURI[1], resourceURI[2], resourceURI[3]

	vcdClient := meta.(*VCDClient)
	edgeGateway, err := vcdClient.GetEdgeGateway(orgName, vdcName, edgeName)
	if err != nil {
		return nil, fmt.Errorf(errorUnableToFindEdgeGateway, err)
	}

	readLBMonitor, err := edgeGateway.GetLbServiceMonitorByName(monitorName)
	if err != nil {
		return []*schema.ResourceData{}, fmt.Errorf("unable to find load balancer service monitor with ID %s: %s", d.Id(), err)
	}

	dSet(d, "org", orgName)
	dSet(d, "vdc", vdcName)
	dSet(d, "edge_gateway", edgeName)
	dSet(d, "name", monitorName)

	d.SetId(readLBMonitor.ID)
	return []*schema.ResourceData{d}, nil
}

// getLBMonitorType converts schema.ResourceData to *types.LbMonitor and is useful
// for creating API requests
func getLBMonitorType(d *schema.ResourceData) (*types.LbMonitor, error) {
	lbMonitor := &types.LbMonitor{
		Name:       d.Get("name").(string),
		Interval:   d.Get("interval").(int),
		Timeout:    d.Get("timeout").(int),
		Type:       d.Get("type").(string),
		MaxRetries: d.Get("max_retries").(int),
		Expected:   d.Get("expected").(string),
		Method:     d.Get("method").(string),
		URL:        d.Get("url").(string),
		Send:       d.Get("send").(string),
		Receive:    d.Get("receive").(string),
		Extension:  getLBMonitorExtensionType(d),
	}

	return lbMonitor, nil
}

// getLBMonitorExtensionType prepares the specified map for sending via API. It appends newline to every extension as
// per API requirement. Based on the research the underlying structure should not cause problems because duplicate keys
// are not needed and order of the keys does not matter for API.
// Example API call string for Extension field:
// <extension>delay=2
// critical=3
// escape</extension>
func getLBMonitorExtensionType(d *schema.ResourceData) string {
	var extensionString string
	extension := d.Get("extension").(map[string]interface{})
	for k, v := range extension {
		if k != "" && v != "" { // When key and value are given it must look like "content-type=STRING"
			extensionString += k + "=" + v.(string) + "\n"
		} else { // If only key is specified it does not need equals sign. Like "no-body" extension
			extensionString += k + "\n"
		}
	}
	return extensionString
}

// setLBMonitorData sets object state from *types.LbMonitor
func setLBMonitorData(d *schema.ResourceData, lBmonitor *types.LbMonitor) error {
	dSet(d, "interval", lBmonitor.Interval)
	dSet(d, "timeout", lBmonitor.Timeout)
	dSet(d, "max_retries", lBmonitor.MaxRetries)
	dSet(d, "type", lBmonitor.Type)
	// Optional attributes may not be necessary
	dSet(d, "method", lBmonitor.Method)
	dSet(d, "url", lBmonitor.URL)
	dSet(d, "send", lBmonitor.Send)
	dSet(d, "receive", lBmonitor.Receive)
	dSet(d, "expected", lBmonitor.Expected)

	if err := setLBMonitorExtensionData(d, lBmonitor); err != nil {
		return err
	}

	return nil
}

// setLBMonitorExtensionData is responsible for parsing response extension field from API and
// store it in the map. It supports flattening `key=value` or `key` notations. Each of them must be
// separated by newline.
func setLBMonitorExtensionData(d *schema.ResourceData, lBmonitor *types.LbMonitor) error {
	extensionStorage := make(map[string]string)

	if lBmonitor.Extension != "" {
		kvList := strings.Split(lBmonitor.Extension, "\n")
		for _, extensionLine := range kvList {
			// Skip empty lines
			if extensionLine == "" {
				continue
			}

			// When key=extensionLine format is present
			if strings.Contains(extensionLine, "=") {
				keyValue := strings.Split(extensionLine, "=")
				if len(keyValue) != 2 {
					return fmt.Errorf("unable to flatten extension field %s", extensionLine)
				}
				// Populate extension data with key value
				extensionStorage[keyValue[0]] = keyValue[1]
				// If there was no "=" sign then it means whole line is just key. Like `no-body`, `linespan`
			} else {
				extensionStorage[extensionLine] = ""
			}
		}

	}

	return d.Set("extension", extensionStorage)
}
