package storage

import "golang.org/x/sys/windows"

// DiskSpace reports capacity on the physical host filesystem.
func DiskSpace(path string) (Disk, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return Disk{}, err
	}
	var available, total, free uint64
	if err := windows.GetDiskFreeSpaceEx(p, &available, &total, &free); err != nil {
		return Disk{Path: path}, err
	}
	volumePath := make([]uint16, windows.MAX_PATH+1)
	if err := windows.GetVolumePathName(p, &volumePath[0], uint32(len(volumePath))); err != nil {
		return Disk{Path: path}, err
	}
	volumeName := make([]uint16, windows.MAX_PATH+1)
	if err := windows.GetVolumeNameForVolumeMountPoint(&volumePath[0], &volumeName[0], uint32(len(volumeName))); err != nil {
		return Disk{Path: path}, err
	}
	return Disk{Path: path, Available: available, Capacity: total, FilesystemID: windows.UTF16ToString(volumeName)}, nil
}
