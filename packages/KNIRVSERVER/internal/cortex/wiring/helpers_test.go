package wiring

import "os"

func osReadFile(name string) ([]byte, error) { return os.ReadFile(name) }
