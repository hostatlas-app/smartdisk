// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package macos

// Minimal libusb-1.0 binding. libusb is loaded with dlopen at runtime, so
// smartdisk still starts (without USB-SMART) when libusb is not installed.

/*
#include <dlfcn.h>
#include <stdint.h>
#include <stdlib.h>

typedef struct {
	uint8_t  bLength, bDescriptorType;
	uint16_t bcdUSB;
	uint8_t  bDeviceClass, bDeviceSubClass, bDeviceProtocol, bMaxPacketSize0;
	uint16_t idVendor, idProduct, bcdDevice;
	uint8_t  iManufacturer, iProduct, iSerialNumber, bNumConfigurations;
} usb_dev_desc;

static void *lib;
static int  (*p_init)(void **);
static void (*p_exit)(void *);
static long (*p_get_device_list)(void *, void ***);
static void (*p_free_device_list)(void **, int);
static int  (*p_get_device_descriptor)(void *, usb_dev_desc *);
static int  (*p_open)(void *, void **);
static void (*p_close)(void *);
static int  (*p_get_string_descriptor_ascii)(void *, uint8_t, unsigned char *, int);
static int  (*p_detach_kernel_driver)(void *, int);
static int  (*p_attach_kernel_driver)(void *, int);
static int  (*p_claim_interface)(void *, int);
static int  (*p_release_interface)(void *, int);
static int  (*p_set_interface_alt_setting)(void *, int, int);
static int  (*p_bulk_transfer)(void *, unsigned char, unsigned char *, int, int *, unsigned int);
static int  (*p_clear_halt)(void *, unsigned char);
static int  (*p_control_transfer)(void *, uint8_t, uint8_t, uint16_t, uint16_t, unsigned char *, uint16_t, unsigned int);
static const char *(*p_error_name)(int);

#define LOAD(name) if (!(p_##name = (__typeof__(p_##name))dlsym(lib, "libusb_" #name))) return "libusb_" #name;

// Returns NULL on success, otherwise the name of what could not be loaded.
static const char *usb_load(const char *path) {
	if (lib) return NULL;
	void *h = dlopen(path, RTLD_NOW | RTLD_LOCAL);
	if (!h) return dlerror();
	lib = h;
	LOAD(init) LOAD(exit) LOAD(get_device_list) LOAD(free_device_list)
	LOAD(get_device_descriptor) LOAD(open) LOAD(close) LOAD(get_string_descriptor_ascii)
	LOAD(detach_kernel_driver) LOAD(attach_kernel_driver) LOAD(claim_interface)
	LOAD(release_interface) LOAD(bulk_transfer) LOAD(clear_halt) LOAD(control_transfer)
	LOAD(set_interface_alt_setting)
	LOAD(error_name)
	return NULL;
}

static int  u_init(void **ctx) { return p_init(ctx); }
static void u_exit(void *ctx) { p_exit(ctx); }
static long u_get_device_list(void *ctx, void ***list) { return p_get_device_list(ctx, list); }
static void u_free_device_list(void **list) { p_free_device_list(list, 1); }
static void *u_list_at(void **list, long i) { return list[i]; }
static int  u_get_device_descriptor(void *dev, usb_dev_desc *d) { return p_get_device_descriptor(dev, d); }
static int  u_open(void *dev, void **h) { return p_open(dev, h); }
static void u_close(void *h) { p_close(h); }
static int  u_string(void *h, uint8_t idx, unsigned char *buf, int len) { return p_get_string_descriptor_ascii(h, idx, buf, len); }
static int  u_detach(void *h, int iface) { return p_detach_kernel_driver(h, iface); }
static int  u_attach(void *h, int iface) { return p_attach_kernel_driver(h, iface); }
static int  u_claim(void *h, int iface) { return p_claim_interface(h, iface); }
static int  u_release(void *h, int iface) { return p_release_interface(h, iface); }
static int  u_setalt(void *h, int iface, int alt) { return p_set_interface_alt_setting(h, iface, alt); }
static int  u_bulk(void *h, unsigned char ep, unsigned char *data, int len, int *done, unsigned int timeout) {
	return p_bulk_transfer(h, ep, data, len, done, timeout);
}
static int  u_clear_halt(void *h, unsigned char ep) { return p_clear_halt(h, ep); }
static int  u_control(void *h, uint8_t rt, uint8_t req, uint16_t val, uint16_t idx, unsigned char *data, uint16_t len, unsigned int timeout) {
	return p_control_transfer(h, rt, req, val, idx, data, len, timeout);
}
static const char *u_error_name(int code) { return p_error_name(code); }
*/
import "C"

import (
	"errors"
	"fmt"
	"os"
	"time"
	"unsafe"

	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/sat"
)

func loadLibusb() error {
	for _, p := range LibusbCandidates(engineExecutable()) {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		cp := C.CString(p)
		res := C.usb_load(cp)
		C.free(unsafe.Pointer(cp))
		if res == nil {
			return nil
		}
		return fmt.Errorf("cannot load libusb from %s: %s", p, C.GoString(res))
	}
	return ErrNoLibusb
}

func usbErr(op string, rc C.int) error {
	if rc >= 0 {
		return nil
	}
	return &USBError{Op: op, Code: int(rc), Name: C.GoString(C.u_error_name(rc))}
}

func ms(d time.Duration) C.uint {
	return C.uint(max(d.Milliseconds(), 1))
}

// usbContext is an initialized libusb context.
type usbContext struct{ ctx unsafe.Pointer }

func newUSBContext() (*usbContext, error) {
	if err := loadLibusb(); err != nil {
		return nil, err
	}
	var ctx unsafe.Pointer
	if err := usbErr("libusb_init", C.u_init(&ctx)); err != nil {
		return nil, err
	}
	return &usbContext{ctx}, nil
}

// USBHandle is an opened USB device; it implements sat.Handle.
type USBHandle struct {
	h   unsafe.Pointer
	ctx *usbContext
}

var _ sat.Handle = (*USBHandle)(nil)

// OpenUSB opens the USB adapter of a disk: the device with its vendor and
// product ID whose serial string matches (any such device when the adapter
// reports no serial). Close it when done.
func OpenUSB(u *disk.USB) (*USBHandle, error) {
	if u == nil {
		return nil, errors.New("not a USB disk")
	}
	c, err := newUSBContext()
	if err != nil {
		return nil, err
	}
	h, err := c.open(u.VendorID, u.ProductID, u.Serial)
	if err != nil {
		C.u_exit(c.ctx)
		return nil, err
	}
	return h, nil
}

func (c *usbContext) open(vid, pid uint16, serial string) (*USBHandle, error) {
	var list *unsafe.Pointer
	n := C.u_get_device_list(c.ctx, &list)
	if n < 0 {
		return nil, usbErr("libusb_get_device_list", C.int(n))
	}
	defer C.u_free_device_list(list)

	var lastErr error
	for i := C.long(0); i < n; i++ {
		dev := C.u_list_at(list, i)
		var d C.usb_dev_desc
		if C.u_get_device_descriptor(dev, &d) < 0 || uint16(d.idVendor) != vid || uint16(d.idProduct) != pid {
			continue
		}
		var h unsafe.Pointer
		if err := usbErr("libusb_open", C.u_open(dev, &h)); err != nil {
			lastErr = err
			continue
		}
		uh := &USBHandle{h: h, ctx: c}
		if serial == "" || uh.stringDesc(uint8(d.iSerialNumber)) == serial {
			return uh, nil
		}
		C.u_close(h)
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("USB device %04x:%04x not found", vid, pid)
}

// Close closes the device and its libusb context.
func (u *USBHandle) Close() {
	C.u_close(u.h)
	C.u_exit(u.ctx.ctx)
}

func (u *USBHandle) stringDesc(idx uint8) string {
	if idx == 0 {
		return ""
	}
	buf := make([]byte, 256)
	n := C.u_string(u.h, C.uint8_t(idx), (*C.uchar)(unsafe.Pointer(&buf[0])), C.int(len(buf)))
	if n < 0 {
		return ""
	}
	return string(buf[:n])
}

func (u *USBHandle) DetachKernelDriver(iface int) error {
	return usbErr("libusb_detach_kernel_driver", C.u_detach(u.h, C.int(iface)))
}

func (u *USBHandle) AttachKernelDriver(iface int) error {
	return usbErr("libusb_attach_kernel_driver", C.u_attach(u.h, C.int(iface)))
}

func (u *USBHandle) ClaimInterface(iface int) error {
	return usbErr("libusb_claim_interface", C.u_claim(u.h, C.int(iface)))
}

func (u *USBHandle) ReleaseInterface(iface int) error {
	return usbErr("libusb_release_interface", C.u_release(u.h, C.int(iface)))
}

// SetAltSetting selects an alternate setting of a claimed interface.
func (u *USBHandle) SetAltSetting(iface, alt int) error {
	return usbErr("libusb_set_interface_alt_setting", C.u_setalt(u.h, C.int(iface), C.int(alt)))
}

func (u *USBHandle) ClearHalt(ep byte) error {
	return usbErr("libusb_clear_halt", C.u_clear_halt(u.h, C.uchar(ep)))
}

// Bulk transfers len(buf) bytes; the direction comes from bit 7 of ep.
func (u *USBHandle) Bulk(ep byte, buf []byte, timeout time.Duration) (int, error) {
	if len(buf) == 0 {
		return 0, nil
	}
	cbuf := C.malloc(C.size_t(len(buf)))
	defer C.free(cbuf)
	cb := unsafe.Slice((*byte)(cbuf), len(buf))
	if ep&0x80 == 0 {
		copy(cb, buf)
	}
	var done C.int
	rc := C.u_bulk(u.h, C.uchar(ep), (*C.uchar)(cbuf), C.int(len(buf)), &done, ms(timeout))
	n := min(max(int(done), 0), len(buf))
	if ep&0x80 != 0 {
		copy(buf, cb[:n])
	}
	return n, usbErr("libusb_bulk_transfer", rc)
}

// Control runs a control transfer; the direction comes from bit 7 of reqType.
func (u *USBHandle) Control(reqType, req uint8, val, idx uint16, buf []byte, timeout time.Duration) (int, error) {
	if len(buf) > 0xFFFF {
		return 0, errors.New("control transfer too large")
	}
	var p unsafe.Pointer
	if len(buf) > 0 {
		p = C.malloc(C.size_t(len(buf)))
		defer C.free(p)
		if reqType&0x80 == 0 {
			copy(unsafe.Slice((*byte)(p), len(buf)), buf)
		}
	}
	rc := C.u_control(u.h, C.uint8_t(reqType), C.uint8_t(req), C.uint16_t(val), C.uint16_t(idx), (*C.uchar)(p), C.uint16_t(len(buf)), ms(timeout))
	if rc > 0 && reqType&0x80 != 0 {
		copy(buf, unsafe.Slice((*byte)(p), min(int(rc), len(buf))))
	}
	return max(int(rc), 0), usbErr("libusb_control_transfer", rc)
}
