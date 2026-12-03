//go:build darwin && cgo

package pressure

/*
#include <mach/mach_host.h>
#include <libproc.h>
*/
import "C"

import (
	"fmt"
	"unsafe"
)

var host = C.mach_host_self()

func ticks() (busy, total uint64, err error) {
	var info C.host_cpu_load_info_data_t
	count := C.mach_msg_type_number_t(unsafe.Sizeof(info) / unsafe.Sizeof(C.integer_t(0)))
	if kr := C.host_statistics(host, C.HOST_CPU_LOAD_INFO, C.host_info_t(unsafe.Pointer(&info)), &count); kr != C.KERN_SUCCESS {
		return 0, 0, fmt.Errorf("host_statistics: kern_return %d", kr)
	}
	for _, t := range info.cpu_ticks {
		total += uint64(t)
	}
	return total - uint64(info.cpu_ticks[C.CPU_STATE_IDLE]), total, nil
}

func vm() (vmCounts, error) {
	var info C.vm_statistics64_data_t
	count := C.mach_msg_type_number_t(C.HOST_VM_INFO64_COUNT)
	if kr := C.host_statistics64(host, C.HOST_VM_INFO64, C.host_info64_t(unsafe.Pointer(&info)), &count); kr != C.KERN_SUCCESS {
		return vmCounts{}, fmt.Errorf("host_statistics64: kern_return %d", kr)
	}
	page := uint64(C.vm_kernel_page_size)
	return vmCounts{
		swapIns:    uint64(info.swapins),
		compressed: uint64(info.total_uncompressed_pages_in_compressor) * page,
		compressor: uint64(info.compressor_page_count) * page,
	}, nil
}

// footprint is the kernel's physical footprint of pid: what Activity Monitor shows, resident plus compressed.
func footprint(pid int) (uint64, bool) {
	var info C.struct_rusage_info_v2
	if C.proc_pid_rusage(C.int(pid), C.RUSAGE_INFO_V2, (*C.rusage_info_t)(unsafe.Pointer(&info))) != 0 {
		return 0, false
	}
	return uint64(info.ri_phys_footprint), true
}
