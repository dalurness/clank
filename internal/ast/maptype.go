package ast

// MapType rebuilds a type expression with each type directly inside it
// replaced by typ, and each effect row by effs.
func MapType(te TypeExpr, typ func(TypeExpr) TypeExpr, effs func([]EffectRef) []EffectRef) TypeExpr {
	list := func(ts []TypeExpr) []TypeExpr {
		if ts == nil {
			return nil
		}
		out := make([]TypeExpr, len(ts))
		for i, t := range ts {
			out[i] = typ(t)
		}
		return out
	}
	switch t := te.(type) {
	case TypeGeneric:
		t.Args = list(t.Args)
		return t
	case TypeList:
		t.Element = typ(t.Element)
		return t
	case TypeTuple:
		t.Elements = list(t.Elements)
		return t
	case TypeRecord:
		fields := make([]RecordTypeField, len(t.Fields))
		for i, f := range t.Fields {
			f.Type = typ(f.Type)
			fields[i] = f
		}
		t.Fields = fields
		return t
	case TypeUnion:
		t.Left, t.Right = typ(t.Left), typ(t.Right)
		return t
	case TypeFn:
		t.Param, t.Result = typ(t.Param), typ(t.Result)
		t.Effects, t.Subtracted = effs(t.Effects), effs(t.Subtracted)
		return t
	case TypeRefined:
		t.Base = typ(t.Base)
		return t
	case TypeBorrow:
		t.Inner = typ(t.Inner)
		return t
	case TypeTagProject:
		t.Base = typ(t.Base)
		return t
	case TypeTypeFilter:
		t.Base, t.FilterType = typ(t.Base), typ(t.FilterType)
		return t
	case TypePick:
		t.Base = typ(t.Base)
		return t
	case TypeOmit:
		t.Base = typ(t.Base)
		return t
	}
	return te
}

// MapSig rebuilds a signature in the same way.
func MapSig(s TypeSig, typ func(TypeExpr) TypeExpr, effs func([]EffectRef) []EffectRef) TypeSig {
	params := make([]TypeSigParam, len(s.Params))
	for i, p := range s.Params {
		params[i] = TypeSigParam{Name: p.Name, Type: typ(p.Type)}
	}
	s.Params = params
	s.Effects, s.Subtracted = effs(s.Effects), effs(s.Subtracted)
	s.ReturnType = typ(s.ReturnType)
	return s
}
