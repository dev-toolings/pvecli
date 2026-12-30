package pve

import (
	"context"
	"net/url"
	"strconv"
)

// ResizeOptions are the parameters of a disk resize.
//
// Size is absolute ("40G") or relative ("+10G"). PVE only grows disks.
type ResizeOptions struct {
	Disk string
	Size string
}

// Values renders the options as the payload that will be sent, so --dry-run and
// the request cannot drift apart.
func (o ResizeOptions) Values() url.Values {
	return url.Values{"disk": {o.Disk}, "size": {o.Size}}
}

// ResizeDisk grows a disk of a VM and returns the UPID of the task.
//
// PUT /nodes/{node}/qemu/{vmid}/resize
func (c *Client) ResizeDisk(ctx context.Context, node string, vmid int, o ResizeOptions) (string, error) {
	var upid string
	if err := c.post(ctx, epQemuResize, []string{node, strconv.Itoa(vmid)}, o.Values(), &upid); err != nil {
		return "", err
	}
	return upid, nil
}

// ResizePath renders the resize path, for --dry-run.
func ResizePath(node string, vmid int) string {
	return epQemuResize.Path(node, strconv.Itoa(vmid))
}
