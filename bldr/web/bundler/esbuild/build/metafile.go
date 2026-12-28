package bldr_web_bundler_esbuild_build

import "github.com/aperturerobotics/fastjson"

// EsbuildMetafile represents an esbuild build metafile.
type EsbuildMetafile struct {
	// Inputs maps source file paths to their input metadata.
	Inputs map[string]EsbuildMetafileInput `json:"inputs"`
	// Outputs maps output file paths to their output metadata.
	Outputs map[string]EsbuildMetaFileOutput `json:"outputs"`
}

// ParseEsbuildMetafile parses an esbuild metafile with the shared fastjson path.
func ParseEsbuildMetafile(dat []byte) (*EsbuildMetafile, error) {
	// Parse the esbuild JSON document before reading its input and output records.
	var p fastjson.Parser
	v, err := p.ParseBytes(dat)
	if err != nil {
		return nil, err
	}

	// Collect the input sizes and output metadata from the parsed document.
	meta := &EsbuildMetafile{
		Inputs:  make(map[string]EsbuildMetafileInput),
		Outputs: make(map[string]EsbuildMetaFileOutput),
	}
	if inputs := v.GetObject("inputs"); inputs != nil {
		inputs.Visit(func(k []byte, iv *fastjson.Value) {
			meta.Inputs[string(k)] = parseEsbuildMetafileInput(iv)
		})
	}
	if outputs := v.GetObject("outputs"); outputs != nil {
		outputs.Visit(func(k []byte, ov *fastjson.Value) {
			meta.Outputs[string(k)] = parseEsbuildMetaFileOutput(ov)
		})
	}
	return meta, nil
}

func parseEsbuildMetafileInput(v *fastjson.Value) EsbuildMetafileInput {
	if v == nil {
		return EsbuildMetafileInput{}
	}
	return EsbuildMetafileInput{
		Bytes: v.GetInt("bytes"),
	}
}

func parseEsbuildMetaFileOutput(v *fastjson.Value) EsbuildMetaFileOutput {
	if v == nil {
		return EsbuildMetaFileOutput{}
	}
	return EsbuildMetaFileOutput{
		Bytes:      v.GetInt("bytes"),
		EntryPoint: string(v.GetStringBytes("entryPoint")),
		CssBundle:  string(v.GetStringBytes("cssBundle")),
	}
}
