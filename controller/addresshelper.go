package controller

import (
	"eDBG/utils"
	// "fmt"
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type Address struct {
	LibInfo    *LibraryInfo
	Offset     uint64
	Permission string
	Absolute   uint64
}

type CachedLibInfo struct {
	LibInfo    *LibraryInfo
	BaseAddr   uint64
	Offset     uint64
	EndAddr    uint64
	Permission string
}

var DoneLib []*CachedLibInfo

func NewAddress(libInfo *LibraryInfo, offset uint64) *Address {
	return &Address{
		LibInfo:    libInfo,
		Offset:     offset,
		Permission: "rwxp",
	}
}
func (this *Address) IsAnouymous() bool {
	return this.LibInfo.LibName == "UNNAMED"
}
func Equals(a *Address, b *Address) bool {
	if !a.IsAnouymous() && a.LibInfo.LibName == b.LibInfo.LibName && a.Offset == b.Offset {
		return true
	}
	if a.Absolute == b.Absolute && a.Absolute != 0 {
		return true
	}
	return false
}

func (this *Process) ParseAddress(address uint64) (*Address, error) {
	for _, lib := range DoneLib {
		if lib.BaseAddr <= address && address < lib.EndAddr {
			return &Address{
				Absolute:   address,
				LibInfo:    lib.LibInfo,
				Offset:     address - lib.BaseAddr + lib.Offset,
				Permission: lib.Permission,
			}, nil
		}
	}
	return this.ParseAddressNew(address)
}

func (this *Process) ParseIdaAddress(address uint64) (*Address, error) {
	for _, lib := range DoneLib {
		if lib.BaseAddr <= address && address < lib.EndAddr {
			return &Address{
				Absolute:   address,
				LibInfo:    lib.LibInfo,
				Offset:     address - lib.BaseAddr,
				Permission: lib.Permission,
			}, nil
		}
	}
	return this.ParseAddressNew(address)
}

func (this *Process) ParseAddressNew(address uint64) (*Address, error) {
	maps, err := this.GetCurrentMaps()
	if err != nil {
		return &Address{Absolute: address}, err
	}
	addressParsed, err := maps.ParseAbsoluteAddress(this, address)
	if err != nil {
		return &Address{Absolute: address}, err
	}
	addressParsed.Absolute = address
	return addressParsed, nil
}

func (this *ProcMaps) ParseAbsoluteAddress(process *Process, address uint64) (*Address, error) {
	for _, seg := range this.segments {
		if seg.baseAddr <= address && address < seg.endAddr {
			if strings.HasPrefix(seg.libPath, "UNNAMED") || strings.HasPrefix(seg.libPath, "[") {
				return &Address{LibInfo: &LibraryInfo{LibName: "UNNAMED"}}, nil // 忽略匿名地址
			}

			if strings.HasSuffix(seg.libName, ".apk") {
				apk_path := seg.libPath
				lib := &LibraryInfo{Process: process, RealFilePath: apk_path}
				off := address - seg.baseAddr + seg.off
				zf, err := zip.OpenReader(apk_path)
				if err != nil {
					return &Address{}, err
				}
				for _, f := range zf.File {
					if strings.HasPrefix(f.Name, "lib/arm64-v8a") {
						offset, err := f.DataOffset()
						if err != nil {
							return &Address{}, err
						}
						if uint64(offset) <= off && off < uint64(offset)+f.UncompressedSize64 {
							parts := strings.Split(f.Name, "/")
							lib.LibName = parts[len(parts)-1]
							lib.LibPath = filepath.Join(process.ExecPath, lib.LibName)
							lib.NonElfOffset = uint64(offset)
							if _, err := os.Stat(lib.LibPath); err != nil {
								srcFile, err := f.Open()
								if err != nil {
									return &Address{}, err
								}
								dstFile, err := os.OpenFile(lib.LibPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, f.Mode())
								if err != nil {
									panic(err)
								}
								if _, err := io.Copy(dstFile, srcFile); err != nil {
									panic(err)
								}
								dstFile.Close()
								srcFile.Close()
							}

							DoneLib = append(DoneLib, &CachedLibInfo{
								LibInfo:    lib,
								BaseAddr:   seg.baseAddr + uint64(offset) - seg.off,
								EndAddr:    seg.baseAddr + uint64(offset) + f.UncompressedSize64 - seg.off,
								Offset:     0,
								Permission: seg.permission,
							})

							return &Address{
								LibInfo:    lib,
								Offset:     off - uint64(offset),
								Permission: seg.permission,
							}, nil
						}

					}
				}

			} else {
				res := &Address{
					LibInfo: &LibraryInfo{
						LibName: seg.libName,
						LibPath: seg.libPath,
						Process: process,
					},
					Offset:     address - seg.baseAddr + seg.off,
					Permission: seg.permission,
				}
				err := res.LibInfo.ParseLibrary()
				if err != nil {
					return &Address{}, err
				}
				DoneLib = append(DoneLib, &CachedLibInfo{
					LibInfo:    res.LibInfo,
					BaseAddr:   seg.baseAddr,
					EndAddr:    seg.endAddr,
					Offset:     seg.off,
					Permission: seg.permission,
				})
				return res, nil
			}
		}
	}
	return &Address{LibInfo: &LibraryInfo{LibName: "UNNAMED"}}, nil
}

// GetAbsoluteAddress resolves an address given by its file offset.
func (this *Process) GetAbsoluteAddress(address *Address) (uint64, error) {
	if address.Absolute != 0 {
		return address.Absolute, nil
	}
	virtual, err := utils.ConvertFileOffsetToVirtualOffset(address.LibInfo.LibPath, address.Offset)
	if err != nil {
		return 0, err
	}
	address.Absolute, err = this.ResolveVirtualOffset(address.LibInfo, virtual)
	return address.Absolute, err
}

// ResolveVirtualOffset returns where a virtual offset of a loaded library is in memory.
// Unlike a file offset, it belongs to one place only: neighbouring segments can map the
// same page of the file.
func (this *Process) ResolveVirtualOffset(lib *LibraryInfo, offset uint64) (uint64, error) {
	if _, err := utils.ConvertVirtualOffsetToFileOffset(lib.LibPath, offset); err != nil {
		return 0, err
	}
	first, err := utils.FirstLoadAddress(lib.LibPath)
	if err != nil {
		return 0, err
	}
	maps, err := this.GetCurrentMaps()
	if err != nil {
		return 0, err
	}
	// The maps are sorted, so the first match is the start of the library.
	for _, seg := range maps.segments {
		if seg.off != lib.NonElfOffset {
			continue
		}
		if seg.libPath == lib.RealFilePath || (lib.NonElfOffset == 0 && seg.libName == lib.LibName) {
			return seg.baseAddr - first + offset, nil
		}
	}
	return 0, fmt.Errorf("Cannot find address %s+%x", lib.LibName, offset)
}
