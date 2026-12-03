package antigravity

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const sourceAntigravityAnnotations = "antigravity_annotations"

var antigravityTitleDir = hookrun.AgentStateDir(Agent{}.Name(), "titles")

const antigravityAnnotationsMaxBytes = 64 << 10

func antigravityAnnotations(in *antigravityHookInput) string {
	transcript := antigravityTranscript(in)
	if transcript == "" {
		return ""
	}
	appData := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(transcript)))))
	return filepath.Join(appData, "annotations", in.id()+".pbtxt")
}

var annotationsTitle = sync.OnceValues(func() (protoreflect.MessageDescriptor, error) {
	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("terma/antigravity/annotations.proto"),
		Package: proto.String("terma.antigravity"),
		Syntax:  proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("ConversationAnnotations"),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name:     proto.String("title"),
				JsonName: proto.String("title"),
				Number:   proto.Int32(1),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
			}},
		}},
	}, nil)
	if err != nil {
		return nil, err
	}
	return file.Messages().Get(0), nil
})

func readAntigravityTitle(path string) (title string, found bool, err error) {
	f, err := os.OpenFile(path, os.O_RDONLY|hookrun.EvidenceOpenFlags, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		return "", false, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", false, err
	}
	if !info.Mode().IsRegular() {
		return "", false, errors.New("annotations are not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, antigravityAnnotationsMaxBytes+1))
	if err != nil {
		return "", false, err
	}
	if len(b) > antigravityAnnotationsMaxBytes {
		return "", false, errors.New("annotations are too long")
	}
	desc, err := annotationsTitle()
	if err != nil {
		return "", false, err
	}
	msg := dynamicpb.NewMessage(desc)
	if err := (prototext.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(b, msg); err != nil {
		return "", false, err
	}
	title = strings.TrimSpace(msg.Get(desc.Fields().Get(0)).String())
	return title, title != "", nil
}

func (c *antigravityConversation) spoolTitle() {
	if !c.held || !c.contentFor().prompts {
		return
	}
	path := antigravityAnnotations(c.in)
	attrs := map[string]any{semconv.GenAIMainAgentNameKey: antigravityTool, semconv.TermaEvidenceSourceKey: sourceAntigravityAnnotations}
	hookrun.SpoolTitle(c.at(c.e), c.r, antigravityTitleDir, c.in.id(), attrs, func() (string, bool, error) {
		return readAntigravityTitle(path)
	})
}
