package store

// cloneData 返回 Data 的完整深拷贝（含全部切片、map 与指针字段），
// 用于写前 Copy-on-Write 与 Snapshot 隔离。
func cloneData(src Data) Data {
	out := Data{
		SchemaVersion:      src.SchemaVersion,
		Folders:            cloneSlice(src.Folders),
		Hashes:             cloneMap(src.Hashes),
		Bindings:           cloneMap(src.Bindings),
		Progress:           cloneMap(src.Progress),
		Animego:            src.Animego,
		Rules:              src.Rules.clone(),
		SourcePlugin:       src.SourcePlugin,
		Associations:       cloneAssociations(src.Associations),
		IdentifyAttempts:   cloneMap(src.IdentifyAttempts),
		IdentifyGeneration: src.IdentifyGeneration,
		Downloads:          cloneDownloads(src.Downloads),
	}
	if src.Torrent != nil {
		t := src.Torrent.clone()
		out.Torrent = &t
	}
	if src.Player != nil {
		p := src.Player.clone()
		out.Player = &p
	}
	return out
}

func cloneSlice[T any](in []T) []T {
	if in == nil {
		return nil
	}
	out := make([]T, len(in))
	copy(out, in)
	return out
}

func cloneMap[K comparable, V any](in map[K]V) map[K]V {
	if in == nil {
		return nil
	}
	out := make(map[K]V, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneAssociations(in map[string]Association) map[string]Association {
	if in == nil {
		return nil
	}
	out := make(map[string]Association, len(in))
	for k, a := range in {
		out[k] = a.clone()
	}
	return out
}

func cloneDownloads(in map[string]Download) map[string]Download {
	if in == nil {
		return nil
	}
	out := make(map[string]Download, len(in))
	for k, d := range in {
		out[k] = d.clone()
	}
	return out
}
