package antigravity

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/t3state"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const sourceAntigravityAnnotations = "antigravity_annotations"

var antigravityTitleDir = hookrun.AgentStateDir(Agent{}.Name(), "titles")

const (
	antigravityAnnotationsMaxBytes = 64 << 10
	antigravityTitleTimeout        = time.Second
)

func antigravityAppData(in *antigravityHookInput) string {
	if appData, ok := antigravityTrajectoryAppData(in); ok {
		return appData
	}
	transcript := antigravityTranscript(in)
	if transcript == "" {
		return ""
	}
	return filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(transcript)))))
}

func antigravityAnnotations(in *antigravityHookInput) string {
	appData := antigravityAppData(in)
	if appData == "" {
		return ""
	}
	return filepath.Join(appData, "annotations", in.id()+".pbtxt")
}

var annotationsTitle = sync.OnceValues(func() (protoreflect.MessageDescriptor, error) {
	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:    new("terma/antigravity/annotations.proto"),
		Package: new("terma.antigravity"),
		Syntax:  new("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: new("ConversationAnnotations"),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name:     new("title"),
				JsonName: new("title"),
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

type antigravityTitle struct {
	Text   string
	Source string
}

func readAntigravityTitleFor(ctx context.Context, appData, id string) (antigravityTitle, bool, error) {
	return readAntigravityTitleForWith(ctx, appData, id, t3state.ReadTitle)
}

func readAntigravityTitleForWith(ctx context.Context, appData, id string, readT3 func(context.Context, string, string) (t3state.Title, bool, error)) (antigravityTitle, bool, error) {
	if appData == "" || id == "" {
		return antigravityTitle{}, false, nil
	}
	annotations := filepath.Join(appData, "annotations", id+".pbtxt")
	if title, found, err := readAntigravityTitle(annotations); err != nil || found {
		return antigravityTitle{Text: title, Source: sourceAntigravityAnnotations}, found, err
	}
	dbPath := t3state.DBPathFromProviderPath(appData)
	if dbPath == "" {
		return antigravityTitle{}, false, nil
	}
	t3Title, ok, err := readT3(ctx, dbPath, id)
	if err != nil || !ok {
		return antigravityTitle{}, false, err
	}
	return antigravityTitle{Text: t3Title.Text, Source: t3state.EvidenceSource}, true, nil
}

func (c *antigravityConversation) spoolTitle(ctx context.Context) {
	if !c.held || !c.contentFor().prompts {
		return
	}
	appData := antigravityAppData(c.in)
	attrs := map[string]any{semconv.GenAIMainAgentNameKey: antigravityTool, semconv.TermaEvidenceSourceKey: sourceAntigravityAnnotations}
	hookrun.SpoolTitleWithSource(c.at(c.e), c.r, antigravityTitleDir, c.in.id(), attrs, func() (string, string, bool, error) {
		readCtx, cancel := context.WithTimeout(ctx, antigravityTitleTimeout)
		defer cancel()
		title, found, err := readAntigravityTitleFor(readCtx, appData, c.in.id())
		return title.Text, title.Source, found, err
	})
}
