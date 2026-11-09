// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

// Native SMART access through Apple's IOKit user clients – the same
// interfaces smartctl uses on macOS (IONVMeSMARTInterface for NVMe,
// IOATASMARTInterface for SATA on Apple's AHCI driver). No root needed.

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
		Boolean ex = false;
		if ((*ifc)->SMARTReadDataThresholds(ifc, (ATASMARTDataThresholds *)thresh) == kIOReturnSuccess) *ok |= 1;
		if ((*ifc)->SMARTReadLogAtAddress(ifc, 0x06, selftest, 512) == kIOReturnSuccess) *ok |= 2;
		if ((*ifc)->SMARTReadLogAtAddress(ifc, 0x01, errlog, 512) == kIOReturnSuccess) *ok |= 4;
		if ((*ifc)->SMARTReturnStatus(ifc, &ex) == kIOReturnSuccess) { *ok |= 8; *exceeded = ex ? 1 : 0; }
		if ((*ifc)->SMARTReadLogAtAddress(ifc, 0x04, devstat, 8 * 512) == kIOReturnSuccess) *ok |= 16;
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
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"unsafe"
)

var errNoNativeSMART = errors.New("no SMART-capable driver for this disk")

func ioReturnString(kr C.IOReturn, stage C.int) string {
	steps := map[C.int]string{1: "driver plug-in", 2: "SMART interface", 3: "identify data", 4: "SMART data"}
	msg := fmt.Sprintf("0x%08x", uint32(kr))
	switch uint32(kr) {
	case 0xe00002c5:
		msg = "device is opened exclusively by another program"
	case 0xe00002c1:
		msg = "not permitted"
	case 0xe00002c7:
		msg = "not supported"
	case 0xe00002d6:
		msg = "timeout"
	}
	return fmt.Sprintf("%s: %s", steps[stage], msg)
}

// readNativeSMART reads SMART data via IOKit without external tools.
func readNativeSMART(bsd string) (*SmartData, error) {
	cname := C.CString(bsd)
	defer C.free(unsafe.Pointer(cname))
	var kind C.int
	svc := C.find_smart_service(cname, &kind)
	if svc == 0 {
		return nil, errNoNativeSMART
	}
	defer C.IOObjectRelease(C.io_object_t(svc))

	switch kind {
	case C.KIND_NVME:
		identify := C.malloc(4096)
		smart := C.malloc(512)
		defer C.free(identify)
		defer C.free(smart)
		var stage C.int
		if kr := C.nvme_read(svc, identify, smart, &stage); kr != C.kIOReturnSuccess {
			return nil, errors.New(ioReturnString(kr, stage))
		}
		id, log := C.GoBytes(identify, 4096), C.GoBytes(smart, 512)
		s := nvmeToSmartData(id, log)
		s.Raw = map[string][]byte{"nvme_identify": id, "nvme_smart_log": log}
		return s, nil

	case C.KIND_ATA:
		bufs := make([]unsafe.Pointer, 5)
		for i := range bufs {
			bufs[i] = C.calloc(1, 512)
			defer C.free(bufs[i])
		}
		devstat := C.calloc(8, 512)
		defer C.free(devstat)
		var ok, exceeded, stage C.int
		if kr := C.ata_read(svc, bufs[0], bufs[1], bufs[2], bufs[3], bufs[4], devstat, &ok, &exceeded, &stage); kr != C.kIOReturnSuccess {
			return nil, errors.New(ioReturnString(kr, stage))
		}
		raw := &usbSMARTRaw{identify: C.GoBytes(bufs[0], 512), data: C.GoBytes(bufs[1], 512)}
		if ok&1 != 0 {
			raw.thresh = C.GoBytes(bufs[2], 512)
		}
		if ok&2 != 0 {
			raw.selftest = C.GoBytes(bufs[3], 512)
		}
		if ok&4 != 0 {
			raw.errlog = C.GoBytes(bufs[4], 512)
		}
		if ok&16 != 0 {
			raw.logs = map[string][]byte{}
			splitSMARTDevstat(C.GoBytes(devstat, 8*512), raw.logs)
		}
		s := raw.toSmartData(loadDriveDB())
		if ok&8 != 0 { // the drive's own verdict beats our threshold check
			s.SmartStatus = &struct {
				Passed bool `json:"passed"`
			}{exceeded == 0}
		}
		return s, nil
	}
	return nil, errNoNativeSMART
}

func le64(b []byte, off int) int64 { return int64(binary.LittleEndian.Uint64(b[off:])) }

func nvmeToSmartData(id, log []byte) *SmartData {
	str := func(from, n int) string { return strings.TrimSpace(strings.TrimRight(string(id[from:from+n]), "\x00")) }
	s := &SmartData{
		SerialNumber:    str(4, 20),
		ModelName:       str(24, 40),
		FirmwareVersion: str(64, 8),
	}
	s.Device.Protocol = "NVMe"
	zero := 0
	s.RotationRate = &zero

	n := &NvmeHealth{
		CriticalWarning:         int(log[0]),
		Temperature:             int(binary.LittleEndian.Uint16(log[1:])) - 273,
		AvailableSpare:          int(log[3]),
		AvailableSpareThreshold: int(log[4]),
		PercentageUsed:          int(log[5]),
		DataUnitsRead:           le64(log, 32), // 128-bit counters; the low 64 bits suffice
		DataUnitsWritten:        le64(log, 48),
		PowerCycles:             le64(log, 112),
		PowerOnHours:            le64(log, 128),
		UnsafeShutdowns:         le64(log, 144),
		MediaErrors:             le64(log, 160),
		NumErrLogEntries:        le64(log, 176),
		WarningTempMinutes:      int64(binary.LittleEndian.Uint32(log[192:])),
		CriticalTempMinutes:     int64(binary.LittleEndian.Uint32(log[196:])),
		ThermalTransitions1:     int64(binary.LittleEndian.Uint32(log[216:])),
		ThermalTransitions2:     int64(binary.LittleEndian.Uint32(log[220:])),
		ThermalSeconds1:         int64(binary.LittleEndian.Uint32(log[224:])),
		ThermalSeconds2:         int64(binary.LittleEndian.Uint32(log[228:])),
	}
	for i := 0; i < 8; i++ { // temperature sensors 1-8 in kelvin, 0 = not implemented
		if k := binary.LittleEndian.Uint16(log[200+2*i:]); k != 0 {
			n.TempSensors = append(n.TempSensors, int(k)-273)
		}
	}
	s.NvmeLog = n
	s.SmartStatus = &struct {
		Passed bool `json:"passed"`
	}{n.CriticalWarning == 0}
	if n.Temperature > -273 {
		s.Temperature = &struct {
			Current int `json:"current"`
		}{n.Temperature}
	}
	s.PowerOnTime = &struct {
		Hours   int64 `json:"hours"`
		Minutes int   `json:"minutes"`
	}{Hours: n.PowerOnHours}
	pc := n.PowerCycles
	s.PowerCycleCount = &pc
	return s
}

// startNativeSelfTest starts a short or extended self-test on a SATA drive
// attached to Apple's driver. NVMe self-tests are not exposed by macOS.
func startNativeSelfTest(bsd string, extended bool) error {
	cname := C.CString(bsd)
	defer C.free(unsafe.Pointer(cname))
	var kind C.int
	svc := C.find_smart_service(cname, &kind)
	if svc == 0 {
		return errNoNativeSMART
	}
	defer C.IOObjectRelease(C.io_object_t(svc))
	if kind != C.KIND_ATA {
		return errors.New("macOS does not let programs start NVMe self-tests")
	}
	ext := C.int(0)
	if extended {
		ext = 1
	}
	if kr := C.ata_selftest(svc, ext); kr != C.kIOReturnSuccess {
		return errors.New(ioReturnString(kr, 4))
	}
	return nil
}
