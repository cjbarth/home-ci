package homeci

// Ubuntu's cloud image as a disk that Hyper-V can convert, without QEMU.
//
// Ubuntu ships its cloud image as qcow2, which Hyper-V cannot read. This reads
// the plain form that Ubuntu uses: no backing file, no encryption, no
// optional features, zlib compression. It refuses anything else. It writes
// the disk as a fixed VHD, a raw disk with a footer, which Hyper-V's
// Convert-VHD turns into a VHDX (hyperv.go).

import (
	"bytes"
	"compress/flate"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"time"
)

const (
	qcowL2Offset   = 0x00FF_FFFF_FFFF_FE00
	qcowCompressed = 1 << 62
	qcowZero       = 1
)

type qcowHeader struct {
	Magic            [4]byte
	Version          uint32
	BackingOffset    uint64
	BackingSize      uint32
	ClusterBits      uint32
	Size             uint64
	CryptMethod      uint32
	L1Size           uint32
	L1Offset         uint64
	RefcountOffset   uint64
	RefcountClusters uint32
	Snapshots        uint32
	SnapshotsOffset  uint64
}

// qcowToVHD writes source's disk to dest as a fixed VHD, and returns the VHD's
// disk size.
func qcowToVHD(source, dest string) (int64, error) {
	image, err := os.Open(source)
	if err != nil {
		return 0, err
	}
	defer image.Close()
	head := make([]byte, 112)
	if _, err := io.ReadFull(image, head); err != nil {
		return 0, fmt.Errorf("%s is not a qcow2 image", source)
	}
	var h qcowHeader
	binary.Read(bytes.NewReader(head), binary.BigEndian, &h)
	incompatible := uint64(0)
	if h.Version == 3 {
		incompatible = binary.BigEndian.Uint64(head[72:])
	}
	if string(h.Magic[:]) != "QFI\xfb" || (h.Version != 2 && h.Version != 3) {
		return 0, fmt.Errorf("%s is not a qcow2 image", source)
	}
	if h.BackingOffset != 0 || h.CryptMethod != 0 || incompatible != 0 || h.ClusterBits < 9 || h.ClusterBits > 21 ||
		h.Size%512 != 0 {
		return 0, fmt.Errorf("%s uses qcow2 features that home-ci does not read", source)
	}
	bits := h.ClusterBits
	cluster := uint64(1) << bits
	perL2 := cluster / 8
	size := h.Size
	if uint64(h.L1Size)*perL2*cluster < size {
		return 0, fmt.Errorf("%s: its L1 table does not cover the disk", source)
	}
	read := func(offset, length uint64) ([]byte, error) {
		data := make([]byte, length)
		if _, err := image.ReadAt(data, int64(offset)); err != nil {
			return nil, fmt.Errorf("%s ends inside one of its tables", source)
		}
		return data, nil
	}
	l1Data, err := read(h.L1Offset, 8*uint64(h.L1Size))
	if err != nil {
		return 0, err
	}
	out, err := os.Create(dest)
	if err != nil {
		return 0, err
	}
	defer out.Close()
	var l2Table uint64
	var l2 []byte
	// A compressed cluster's descriptor: x bits of offset, then the count of
	// 512-byte sectors that it takes after its first one.
	x := 62 - (bits - 8)
	for index := uint64(0); index < (size+cluster-1)/cluster; index++ {
		table := binary.BigEndian.Uint64(l1Data[8*(index/perL2):]) & qcowL2Offset
		if table == 0 {
			continue
		}
		if table != l2Table {
			if l2, err = read(table, cluster); err != nil {
				return 0, err
			}
			l2Table = table
		}
		descriptor := binary.BigEndian.Uint64(l2[8*(index%perL2):])
		var data []byte
		switch {
		case descriptor&qcowCompressed != 0:
			offset := descriptor & (1<<x - 1)
			length := ((descriptor>>x)&(1<<(bits-8)-1)+1)*512 - offset%512
			packed := make([]byte, length)
			n, _ := image.ReadAt(packed, int64(offset))
			data, err = io.ReadAll(io.LimitReader(flate.NewReader(bytes.NewReader(packed[:n])), int64(cluster)))
			if err != nil && len(data) != int(cluster) {
				return 0, fmt.Errorf("%s: cluster %d does not decompress: %w", source, index, err)
			}
		case descriptor&qcowZero != 0 || descriptor&qcowL2Offset == 0:
			continue
		default:
			data = make([]byte, cluster)
			n, _ := image.ReadAt(data, int64(descriptor&qcowL2Offset))
			data = data[:n]
		}
		if uint64(len(data)) != cluster {
			return 0, fmt.Errorf("%s: cluster %d is cut short", source, index)
		}
		if _, err := out.WriteAt(data[:min(cluster, size-index*cluster)], int64(index*cluster)); err != nil {
			return 0, err
		}
	}
	disk := paddedDisk(int64(size))
	if err := out.Truncate(disk); err != nil {
		return 0, err
	}
	if _, err := out.WriteAt(vhdFooter(disk, time.Now()), disk); err != nil {
		return 0, err
	}
	return disk, out.Close()
}

// paddedDisk is size, grown to the next size that the footer's geometry also
// states. Some readers size a VHD by its cylinders, heads and sectors, not by
// its size field. Zeros at the end give them the whole disk; a grown disk is
// what the base gets anyway (Resize-VHD).
func paddedDisk(size int64) int64 {
	cylinders, heads, track := vhdGeometry(size / 512)
	if cylinders*heads*track*512 >= size || cylinders >= 65535 {
		return size
	}
	return (cylinders + 1) * heads * track * 512
}

// vhdFooter is the footer of a fixed VHD of size bytes (Microsoft's VHD
// specification).
func vhdFooter(size int64, at time.Time) []byte {
	footer := make([]byte, 512)
	copy(footer, "conectix")
	binary.BigEndian.PutUint32(footer[8:], 2)
	binary.BigEndian.PutUint32(footer[12:], 0x10000)
	binary.BigEndian.PutUint64(footer[16:], 0xFFFF_FFFF_FFFF_FFFF)
	binary.BigEndian.PutUint32(footer[24:], uint32(at.Unix()-946684800))
	copy(footer[28:], "hmci")
	binary.BigEndian.PutUint32(footer[32:], 0x10000)
	copy(footer[36:], "Wi2k")
	binary.BigEndian.PutUint64(footer[40:], uint64(size))
	binary.BigEndian.PutUint64(footer[48:], uint64(size))
	cylinders, heads, track := vhdGeometry(size / 512)
	binary.BigEndian.PutUint16(footer[56:], uint16(cylinders))
	footer[58] = byte(heads)
	footer[59] = byte(track)
	binary.BigEndian.PutUint32(footer[60:], 2)
	rand.Read(footer[68:84])
	var sum uint32
	for _, b := range footer {
		sum += uint32(b)
	}
	binary.BigEndian.PutUint32(footer[64:], ^sum)
	return footer
}

// vhdGeometry is the cylinders, heads and sectors per track, as the
// specification computes them.
func vhdGeometry(sectors int64) (int64, int64, int64) {
	sectors = min(sectors, 65535*16*255)
	var track, heads int64
	if sectors >= 65535*16*63 {
		track, heads = 255, 16
	} else {
		track = 17
		heads = max(4, (sectors/track+1023)/1024)
		if sectors/track >= heads*1024 || heads > 16 {
			track, heads = 31, 16
		}
		if sectors/track >= heads*1024 {
			track, heads = 63, 16
		}
	}
	return sectors / track / heads, heads, track
}
