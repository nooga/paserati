package vm

import "testing"

// proxyOnPlainChain is process-wide and never cleared, so a script test can
// only show that *some* hook set it. Each hook is checked here on its own,
// from a cleared flag, as the first Proxy-prototype assignment.
func TestProxyOnPlainChainSetByEachPrototypeWriter(t *testing.T) {
	was := proxyOnPlainChain.Load()
	t.Cleanup(func() {
		if was {
			proxyOnPlainChain.Store(true)
		}
	})
	proxy := NewProxy(NewObject(Null), NewObject(Null))

	proxyOnPlainChain.Store(false)
	_ = NewObject(NewObject(Null)) // a plain prototype leaves it clear
	if proxyOnPlainChain.Load() {
		t.Fatal("NewObject with a plain prototype set the flag")
	}
	_ = NewObject(proxy)
	if !proxyOnPlainChain.Load() {
		t.Fatal("NewObject with a Proxy prototype did not set the flag")
	}

	proxyOnPlainChain.Store(false)
	po := NewObject(Null).AsPlainObject()
	if !po.SetPrototype(proxy) {
		t.Fatal("SetPrototype refused the proxy")
	}
	if !proxyOnPlainChain.Load() {
		t.Fatal("SetPrototype with a Proxy did not set the flag")
	}
}
