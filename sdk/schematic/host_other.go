//go:build !wasip1

package schematic

func invokeData([]byte) ([]byte, error)     { return nil, ErrNoHost }
func invokeLogic([]byte) ([]byte, error)    { return nil, ErrNoHost }
func invokeOutbound([]byte) ([]byte, error) { return nil, ErrNoHost }
