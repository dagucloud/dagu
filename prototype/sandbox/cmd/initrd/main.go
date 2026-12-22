// Command initrd packs the guest init as an initramfs.
package main

import (
	"bytes"
	"fmt"
	"os"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: initrd <init> <output>")
		os.Exit(2)
	}
	data, err := os.ReadFile(os.Args[1])
	if err == nil {
		var b bytes.Buffer
		// Go opens /dev/null at start when the VM has no console.
		add(&b, 1, "dev", 0o040755, 0, 0, nil)
		add(&b, 2, "dev/null", 0o020666, 1, 3, nil)
		add(&b, 3, "init", 0o100755, 0, 0, data)
		add(&b, 4, "TRAILER!!!", 0, 0, 0, nil)
		err = os.WriteFile(os.Args[2], b.Bytes(), 0o600)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// add writes one entry in the "newc" cpio format.
func add(b *bytes.Buffer, inode int, name string, mode uint32, major, minor int, data []byte) {
	fmt.Fprintf(b, "070701%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x",
		inode, mode, 0, 0, 1, 0, len(data), 0, 0, major, minor, len(name)+1, 0)
	b.WriteString(name + "\x00")
	pad(b)
	b.Write(data)
	pad(b)
}

func pad(b *bytes.Buffer) {
	for b.Len()%4 != 0 {
		b.WriteByte(0)
	}
}
