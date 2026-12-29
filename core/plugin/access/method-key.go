package plugin_access

// MethodKey identifies one StarPC RPC method without allocating a joined string.
type MethodKey struct {
	// ServiceID is the StarPC service identifier.
	ServiceID string
	// MethodID is the method name within ServiceID.
	MethodID string
}

// Method constructs a zero-allocation lookup key for serviceID and methodID.
func Method(serviceID, methodID string) MethodKey {
	return MethodKey{ServiceID: serviceID, MethodID: methodID}
}

// String returns the slash-separated service and method name for logs and errors.
func (k MethodKey) String() string {
	return k.ServiceID + "/" + k.MethodID
}
