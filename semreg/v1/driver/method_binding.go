package driver

// TypedCallBinding declares the schema and callback for an existing typed
// entry point on the same member as a manual native method.
type TypedCallBinding struct {
	Schema SchemaRef
	Call   NativeMethod
}

// TypedNativeRegistry is the optional Session.Native port for registering a
// manual method and its typed binding together. Both callbacks belong to the
// same member, instance, scope and generation. The typed callback must honor
// caller cancellation and recheck cancellation and generation at native send.
type TypedNativeRegistry interface {
	NativeRegistry
	MethodWithTypedBinding(NodeRef, MethodSpec, NativeMethod, TypedCallBinding) error
}
