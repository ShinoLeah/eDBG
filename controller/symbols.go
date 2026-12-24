package controller

import (
	"debug/elf"
	"eDBG/config"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// var DoneSymbol []*CachedLibInfo

func (this *Process) ExportSymbols(bias uint64, libpath string, liboffset uint64) error {
	// 判断文件是否为APK
	ext := strings.ToLower(filepath.Ext(libpath))
	isAPK := ext == ".apk"

	// 创建合适的ReaderAt
	var readerAt io.ReaderAt
	var closer io.Closer

	if isAPK {
		file, err := os.Open(libpath)
		if err != nil {
			return fmt.Errorf("Cannot read APK: %v", err)
		}
		closer = file
		readerAt = io.NewSectionReader(file, int64(liboffset), 1<<63-1) // 读取到文件末尾
	} else {
		file, err := os.Open(libpath)
		if err != nil {
			return fmt.Errorf("Cannot read library: %v", err)
		}
		closer = file
		readerAt = file
	}
	defer closer.Close()

	// 解析ELF文件
	f, err := elf.NewFile(readerAt)
	if err != nil {
		return fmt.Errorf("ELF Parse failed: %v", err)
	}

	// 获取动态符号表
	symbols, err := f.DynamicSymbols()
	if err == nil {
		// 遍历所有符号并计算偏移
		for _, sym := range symbols {
			// The value is not an address for imported and thread-local symbols.
			if sym.Section == elf.SHN_UNDEF || elf.ST_TYPE(sym.Info) == elf.STT_TLS {
				continue
			}
			this.Symbols[bias+sym.Value] = sym.Name
		}
	}

	plt := f.Section(".plt")
	gotplt := f.Section(".got.plt")
	dynsym := f.Section(".dynsym")
	if plt == nil || gotplt == nil || dynsym == nil {
		return nil
	}
	symData, err := dynsym.Data()
	// fmt.Println("syms: ", symbol)
	strtab := f.Section(".dynstr")
	if strtab == nil {
		return nil
	}
	strdata, err := strtab.Data()
	if err != nil {
		return nil
	}
	// fmt.Println("strtabs: ", strdata)
	// .got.plt has three reserved slots. Entries of .plt after the 32-byte header are 16
	// bytes, or 24 with branch protection.
	pltSize := uint64(16)
	if slots := gotplt.Size / 8; slots > 3 && plt.Size > 32 && (plt.Size-32)/(slots-3) >= 24 {
		pltSize = 24
	}
	// 解析所有.rela节的重定位项
	for _, section := range f.Sections {
		if section.Type != elf.SHT_RELA {
			continue
		}

		// 读取重定位数据
		data, err := section.Data()
		if err != nil {
			continue
		}

		// 解析每个RELA条目
		entSize := section.Entsize
		if entSize < 24 {
			continue
		}

		n := len(data) / int(entSize)
		for i := 0; i < n; i++ {
			// 解析Rela结构
			entry := data[i*int(entSize):]
			offset := binary.LittleEndian.Uint64(entry[0:8])
			info := binary.LittleEndian.Uint64(entry[8:16])
			symIdx := uint32(info >> 32)
			typ := elf.R_AARCH64(info & 0xffffffff)

			// 只处理JUMP_SLOT类型
			if typ != elf.R_AARCH64_JUMP_SLOT {
				continue
			}

			// 获取符号信息
			symEntrySize := 24 // Elf64_Sym结构体大小
			if int(symIdx)*symEntrySize >= len(symData) {
				continue
			}

			symEntry := symData[symIdx*uint32(symEntrySize):]
			nameOffset := binary.LittleEndian.Uint32(symEntry[0:4])

			if int(nameOffset) >= len(strdata) {
				continue
			}

			// 提取符号名
			var name string
			for j := nameOffset; strdata[j] != 0; j++ {
				name += string(strdata[j])
			}

			// 计算PLT条目地址
			// GOT偏移公式: (offset - gotplt.Addr) / 8 - 3
			pltIndex := (offset-gotplt.Addr)/8 - 3

			pltAddr := plt.Addr + 32 + pltIndex*pltSize

			this.Symbols[bias+pltAddr] = name
		}
	}

	return nil
}

// loadBias returns the difference between addresses in a loaded library and its virtual
// offsets. The library can be loaded more than once, so address selects the copy.
func (this *Process) loadBias(address uint64, lib *LibraryInfo) (uint64, error) {
	f, err := elf.Open(lib.LibPath)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var first, end uint64
	for _, prog := range f.Progs {
		if prog.Type != elf.PT_LOAD {
			continue
		}
		if end == 0 {
			first = prog.Vaddr - prog.Off
		}
		end = prog.Vaddr + prog.Memsz
	}
	maps, err := this.GetCurrentMaps()
	if err != nil {
		return 0, err
	}
	for _, seg := range maps.segments {
		if seg.off != lib.NonElfOffset || seg.libPath != lib.RealFilePath {
			continue
		}
		bias := seg.baseAddr - first
		if seg.baseAddr <= address && address-bias < end {
			return bias, nil
		}
	}
	return 0, fmt.Errorf("Cannot find the start of %s", lib.LibName)
}

func (this *Process) GetSymbol(address uint64) string {
	if sym, ok := this.Symbols[address]; ok {
		return fmt.Sprintf("%s<%s>%s", config.GREEN, sym, config.NC)
	}

	addressInfo, err := this.ParseAddress(address)
	if err != nil {
		return ""
	}

	if addressInfo.IsAnouymous() {
		return ""
	}

	bias, biasErr := this.loadBias(address, addressInfo.LibInfo)
	if biasErr == nil && !addressInfo.LibInfo.SymbolExtracted {
		_ = this.ExportSymbols(bias, addressInfo.LibInfo.RealFilePath, addressInfo.LibInfo.NonElfOffset)
		addressInfo.LibInfo.SymbolExtracted = true

		if sym, ok := this.Symbols[address]; ok {
			return fmt.Sprintf("%s<%s>%s", config.GREEN, sym, config.NC)
		}
	}

	displayOffset := addressInfo.Offset

	if biasErr == nil && config.SHOW_VERTUAL {
		displayOffset = address - bias
	}

	return fmt.Sprintf("%s<%s+0x%x>%s", config.GREEN, addressInfo.LibInfo.LibName, displayOffset, config.NC)
}
