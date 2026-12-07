// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package macos

// Native SMART access through Apple's IOKit user clients – the same
// interfaces smartctl uses on macOS (IONVMeSMARTInterface for NVMe,
// IOATASMARTInterface for SATA on Apple's AHCI driver). No root needed.
// This file only moves bytes; DecodeNative interprets them.

/*
#cgo LDFLAGS: -framework IOKit -framework CoreFoundation
#include <stdlib.h>
#include <IOKit/IOKitLib.h>
#include <IOKit/IOCFPlugIn.h>
#include <IOKit/storage/ata/ATASMARTLib.h>
#include <IOKit/storage/nvme/NVMeSMARTLibExternal.h>

enum { KIND_NONE = 0, KIND_ATA = 1, KIND_NVME = 2 };

static int has_prop(io_registry_entry_t e, const char *key) {
	CFStringRef k = CFStringCreateWithCString(kCFAllocatorDefault, key, kCFStringEncodingUTF8);
	CFTypeRef p = IORegistryEntryCreateCFProperty(e, k, kCFAllocatorDefault, 0);
	CFRelease(k);
	if (p) { CFRelease(p); return 1; }
	return 0;
}

// Walks up from the BSD disk to the first SMART-capable ancestor.
static io_service_t find_smart_service(const char *bsd, int *kind) {
	*kind = KIND_NONE;
	CFMutableDictionaryRef m = IOBSDNameMatching(kIOMainPortDefault, 0, bsd);
	if (!m) return 0;
	io_registry_entry_t obj = IOServiceGetMatchingService(kIOMainPortDefault, m);
	while (obj) {
		if (has_prop(obj, kIOPropertyNVMeSMARTCapableKey)) { *kind = KIND_NVME; return obj; }
		if (has_prop(obj, kIOPropertySMARTCapableKey))     { *kind = KIND_ATA;  return obj; }
		io_registry_entry_t parent = 0;
		kern_return_t kr = IORegistryEntryGetParentEntry(obj, kIOServicePlane, &parent);
		IOObjectRelease(obj);
		obj = (kr == KERN_SUCCESS) ? parent : 0;
	}
	return 0;
}

// stage reports which step failed: 1 plugin, 2 interface, 3 identify, 4 SMART data.
static IOReturn nvme_read(io_service_t svc, void *identify, void *smart, int *stage) {
	IOCFPlugInInterface **plugin = NULL;
	SInt32 score = 0;
	IOReturn kr = IOCreatePlugInInterfaceForService(svc, kIONVMeSMARTUserClientTypeID, kIOCFPlugInInterfaceID, &plugin, &score);
	if (kr != kIOReturnSuccess || !plugin) { *stage = 1; return kr ? kr : kIOReturnError; }
	IONVMeSMARTInterface **ifc = NULL;
	HRESULT hr = (*plugin)->QueryInterface(plugin, CFUUIDGetUUIDBytes(kIONVMeSMARTInterfaceID), (LPVOID *)&ifc);
	if (hr != S_OK || !ifc) { IODestroyPlugInInterface(plugin); *stage = 2; return kIOReturnError; }
	*stage = 3;
	kr = (*ifc)->GetIdentifyData(ifc, identify, 0);
	if (kr == kIOReturnSuccess) {
		*stage = 4;
		kr = (*ifc)->SMARTReadData(ifc, (NVMeSMARTData *)smart);
	}
	(*ifc)->Release(ifc);
	IODestroyPlugInInterface(plugin);
	return kr;
}

// ok bits: 1 thresholds, 2 self-test log, 4 error log, 8 status valid, 16 device statistics (8 pages);
// *exceeded from SMART RETURN STATUS.
static IOReturn ata_read(io_service_t svc, void *identify, void *data, void *thresh, void *selftest, void *errlog,
                         void *devstat, int *ok, int *exceeded, int *stage) {
	IOCFPlugInInterface **plugin = NULL;
	SInt32 score = 0;
	*ok = 0;
	IOReturn kr = IOCreatePlugInInterfaceForService(svc, kIOATASMARTUserClientTypeID, kIOCFPlugInInterfaceID, &plugin, &score);
	if (kr != kIOReturnSuccess || !plugin) { *stage = 1; return kr ? kr : kIOReturnError; }
	IOATASMARTInterface **ifc = NULL;
	HRESULT hr = (*plugin)->QueryInterface(plugin, CFUUIDGetUUIDBytes(kIOATASMARTInterfaceID), (LPVOID *)&ifc);
	if (hr != S_OK || !ifc) { IODestroyPlugInInterface(plugin); *stage = 2; return kIOReturnError; }
	UInt32 got = 0;
	*stage = 3;
	kr = (*ifc)->GetATAIdentifyData(ifc, identify, 512, &got);
	if (kr == kIOReturnSuccess) {
		*stage = 4;
		kr = (*ifc)->SMARTReadData(ifc, (ATASMARTData *)data);
	}
	if (kr == kIOReturnSuccess) {
		// Only what the drive says it has: a log it does not keep makes some
		// USB adapters (ASMedia in UAS mode) hang until they are reset – the
		// disk drops off. As smartctl does: SMART data byte 367 bit 4 for
		// self-tests, byte 370 bit 0 for error logging, the log directory
		// for Device Statistics.
		const unsigned char *d = (const unsigned char *)data;
		int selftests = d[367] & 0x10, errlogging = d[370] & 0x01;
		Boolean ex = false;
		if ((*ifc)->SMARTReadDataThresholds(ifc, (ATASMARTDataThresholds *)thresh) == kIOReturnSuccess) *ok |= 1;
		if (selftests && (*ifc)->SMARTReadLogAtAddress(ifc, 0x06, selftest, 512) == kIOReturnSuccess) *ok |= 2;
		if (errlogging && (*ifc)->SMARTReadLogAtAddress(ifc, 0x01, errlog, 512) == kIOReturnSuccess) *ok |= 4;
		if ((*ifc)->SMARTReturnStatus(ifc, &ex) == kIOReturnSuccess) { *ok |= 8; *exceeded = ex ? 1 : 0; }
		unsigned char dir[512];
		if (errlogging && (*ifc)->SMARTReadLogAtAddress(ifc, 0x00, dir, 512) == kIOReturnSuccess) {
			int pages = dir[2 * 0x04] | dir[2 * 0x04 + 1] << 8; // sectors of log 0x04
			if (pages > 8) pages = 8;
			if (pages > 0 && (*ifc)->SMARTReadLogAtAddress(ifc, 0x04, devstat, pages * 512) == kIOReturnSuccess) *ok |= 16;
		}
	}
	(*ifc)->Release(ifc);
	IODestroyPlugInInterface(plugin);
	return kr;
}

static IOReturn ata_selftest(io_service_t svc, int extended) {
	IOCFPlugInInterface **plugin = NULL;
	SInt32 score = 0;
	IOReturn kr = IOCreatePlugInInterfaceForService(svc, kIOATASMARTUserClientTypeID, kIOCFPlugInInterfaceID, &plugin, &score);
	if (kr != kIOReturnSuccess || !plugin) return kr ? kr : kIOReturnError;
	IOATASMARTInterface **ifc = NULL;
	HRESULT hr = (*plugin)->QueryInterface(plugin, CFUUIDGetUUIDBytes(kIOATASMARTInterfaceID), (LPVOID *)&ifc);
	if (hr != S_OK || !ifc) { IODestroyPlugInInterface(plugin); return kIOReturnError; }
	kr = (*ifc)->SMARTExecuteOffLineImmediate(ifc, extended ? true : false);
	(*ifc)->Release(ifc);
	IODestroyPlugInInterface(plugin);
	return kr;
}
*/
import "C"

import (
	"errors"
	"unsafe"

	"github.com/hostatlas-app/smartdisk/internal/ata"
)

// ReadNative reads the raw SMART sectors of a disk through IOKit.
func ReadNative(bsd string) (NativeResult, error) {
	cname := C.CString(bsd)
	defer C.free(unsafe.Pointer(cname))
	var kind C.int
	svc := C.find_smart_service(cname, &kind)
	if svc == 0 {
		return NativeResult{}, ErrNoNativeSMART
	}
	defer C.IOObjectRelease(svc)

	switch kind {
	case C.KIND_NVME:
		identify := C.calloc(1, 4096)
		health := C.calloc(1, 512)
		defer C.free(identify)
		defer C.free(health)
		var stage C.int
		if kr := C.nvme_read(svc, identify, health, &stage); kr != C.kIOReturnSuccess {
			return NativeResult{}, errors.New(IOReturnString(uint32(kr), int(stage)))
		}
		return NativeResult{NVMe: true, NVMeIdentify: C.GoBytes(identify, 4096), NVMeHealth: C.GoBytes(health, 512)}, nil

	case C.KIND_ATA:
		var bufs [5]unsafe.Pointer
		for i := range bufs {
			bufs[i] = C.calloc(1, 512)
			defer C.free(bufs[i])
		}
		devstat := C.calloc(8, 512)
		defer C.free(devstat)
		var ok, exceeded, stage C.int
		if kr := C.ata_read(svc, bufs[0], bufs[1], bufs[2], bufs[3], bufs[4], devstat, &ok, &exceeded, &stage); kr != C.kIOReturnSuccess {
			return NativeResult{}, errors.New(IOReturnString(uint32(kr), int(stage)))
		}
		r := NativeResult{ATA: ata.Sectors{Identify: C.GoBytes(bufs[0], 512), SmartData: C.GoBytes(bufs[1], 512)}}
		if ok&1 != 0 {
			r.ATA.Thresholds = C.GoBytes(bufs[2], 512)
		}
		if ok&2 != 0 {
			r.ATA.SelfTestLog = C.GoBytes(bufs[3], 512)
		}
		if ok&4 != 0 {
			r.ATA.ErrorLog = C.GoBytes(bufs[4], 512)
		}
		if ok&8 != 0 {
			r.StatusValid, r.StatusFailing = true, exceeded != 0
		}
		if ok&16 != 0 {
			r.DevStats = C.GoBytes(devstat, 8*512)
		}
		return r, nil
	}
	return NativeResult{}, ErrNoNativeSMART
}

// StartNativeSelfTest starts a short or extended self-test on a SATA drive
// attached to Apple's driver. macOS exposes neither NVMe self-tests nor a way
// to abort a running test.
func StartNativeSelfTest(bsd string, sub byte) error {
	if sub != ata.SelfTestShort && sub != ata.SelfTestExtended {
		return errors.New("macOS offers no way to abort a self-test on internal drives")
	}
	cname := C.CString(bsd)
	defer C.free(unsafe.Pointer(cname))
	var kind C.int
	svc := C.find_smart_service(cname, &kind)
	if svc == 0 {
		return ErrNoNativeSMART
	}
	defer C.IOObjectRelease(svc)
	if kind != C.KIND_ATA {
		return errors.New("macOS does not let programs start NVMe self-tests")
	}
	ext := C.int(0)
	if sub == ata.SelfTestExtended {
		ext = 1
	}
	if kr := C.ata_selftest(svc, ext); kr != C.kIOReturnSuccess {
		return errors.New(IOReturnString(uint32(kr), 4))
	}
	return nil
}
