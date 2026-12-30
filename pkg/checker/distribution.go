package checker

import "github.com/nooga/paserati/pkg/types"

// resumeDistribution instantiates ct again if it was instantiated before the
// type it distributes over was known (see types.Distribution) and settle, the
// caller's evaluation of deferred types, finds that type now.
func (c *Checker) resumeDistribution(ct *types.ConditionalType, settle func(types.Type) types.Type) (types.Type, bool) {
	d := ct.Distributed
	if d == nil {
		return nil, false
	}
	arg := settle(d.CheckArg())
	if keyof, ok := arg.(*types.KeyofType); ok {
		arg = c.computeKeyofType(keyof.OperandType)
	}
	if arg == nil || types.AwaitsArgument(arg) {
		return nil, false
	}
	return c.substituteTypes(d.Root, d.WithCheckArg(arg)), true
}

// distribute is the types.Distribution of root instantiated with args, less
// the arguments root does not mention: a substitution carries every name in
// scope, and substituting into the arguments of unrelated ones each time the
// conditional is instantiated multiplies the work.
func (c *Checker) distribute(root *types.ConditionalType, args map[string]types.Type) *types.Distribution {
	d := types.Distribute(root, args)
	if d == nil {
		return nil
	}
	names := c.rootMentions[root]
	if names == nil {
		names = map[string]bool{}
		if c.rootMentions == nil {
			c.rootMentions = map[*types.ConditionalType]map[string]bool{}
		}
		c.rootMentions[root] = names
	}
	for name := range d.Args {
		mentioned, known := names[name]
		if !known {
			mentioned, _ = c.objectMayMention(root, map[string]types.Type{name: nil})
			names[name] = mentioned
		}
		if !mentioned {
			delete(d.Args, name)
		}
	}
	return d
}
