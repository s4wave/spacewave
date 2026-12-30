package plugin_access_test

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_access "github.com/s4wave/spacewave/core/plugin/access"
	resource "github.com/s4wave/spacewave/resource"
	"github.com/sirupsen/logrus"
	"github.com/sirupsen/logrus/hooks/test"
)

const (
	// turnServiceID is the GLaDOS service that runs a Forge turn, which the
	// closed table does not list.
	turnServiceID = "glados.sdk.llmsession.LlmSessionResourceService"
	// servedSpaceKey is the installation the serving plugin registered under.
	servedSpaceKey = "space/local/acct1/space-42"
)

// servedInvoker is a countingInvoker one plugin installation serves.
type servedInvoker struct {
	countingInvoker
	// pluginID is the serving plugin.
	pluginID string
	// instanceKey is the installation the plugin registered under.
	instanceKey string
}

// ServingPlugin returns the configured plugin and installation.
func (s *servedInvoker) ServingPlugin() (string, string) {
	return s.pluginID, s.instanceKey
}

// tunnelInvoker is a plugin-served Resource service that reads its stream to
// the end and records the packets that reached it.
type tunnelInvoker struct {
	servedInvoker
	// packets counts the packets delivered to the handler.
	packets int
}

// InvokeMethod reads every packet until the stream ends.
func (i *tunnelInvoker) InvokeMethod(_, _ string, strm srpc.Stream) (bool, error) {
	for {
		if err := strm.MsgRecv(&resource.ResourceRpcPacket{}); err != nil {
			if err == io.EOF {
				err = nil
			}
			return true, err
		}
		i.packets++
	}
}

// packetStream delivers a fixed list of packets, then io.EOF.
type packetStream struct {
	ctxStream
	// packets are the packets left to deliver.
	packets []*resource.ResourceRpcPacket
}

// MsgRecv delivers the next packet.
func (s *packetStream) MsgRecv(msg srpc.Message) error {
	// End the stream once the test sent every packet.
	if len(s.packets) == 0 {
		return io.EOF
	}
	data, err := s.packets[0].MarshalVT()
	if err != nil {
		return err
	}
	s.packets = s.packets[1:]
	return msg.UnmarshalVT(data)
}

// pluginStreamContext returns a call context stamped with a non-host plugin.
func pluginStreamContext(t *testing.T, pluginID, bindingKey string) context.Context {
	return bldr_plugin.WithPluginCaller(t.Context(), &bldr_plugin.PluginCaller{
		PluginId:   pluginID,
		BindingKey: bindingKey,
	})
}

// isDenied reports whether err is the closed table's refusal.
func isDenied(err error) bool {
	return err != nil && strings.Contains(err.Error(), plugin_access.ErrPluginCallerDenied.Error())
}

// TestPluginServedServiceAdmission checks that a plugin may call an unlisted
// service only on a Resource its own installation serves, and that serving a
// Resource never overrides the closed table or the identifier checks.
func TestPluginServedServiceAdmission(t *testing.T) {
	// Name one call per rule, with the plugin and installation behind it.
	le := logrus.NewEntry(logrus.New())
	cases := []struct {
		name       string
		serving    [2]string
		caller     [2]string
		serviceID  string
		methodID   string
		wantDenied bool
	}{
		{"own unlisted service", [2]string{"glados-core", servedSpaceKey}, [2]string{"glados-core", servedSpaceKey}, turnServiceID, "ExecuteForgeTurn", false},
		{"own host-only method", [2]string{"glados-core", servedSpaceKey}, [2]string{"glados-core", servedSpaceKey}, plugin_access.QuestionResourceServiceID, "Answer", true},
		{"own unlisted method on a known service", [2]string{"glados-core", servedSpaceKey}, [2]string{"glados-core", servedSpaceKey}, plugin_access.QuestionResourceServiceID, "FutureMutation", true},
		{"other plugin's service", [2]string{"glados-core", servedSpaceKey}, [2]string{"other-plugin", servedSpaceKey}, turnServiceID, "ExecuteForgeTurn", true},
		{"same plugin in another Space", [2]string{"glados-core", servedSpaceKey}, [2]string{"glados-core", "space/local/acct1/space-43"}, turnServiceID, "ExecuteForgeTurn", true},
		{"global registration", [2]string{"glados-core", ""}, [2]string{"glados-core", servedSpaceKey}, turnServiceID, "ExecuteForgeTurn", true},
		{"no installation on either side", [2]string{"glados-core", ""}, [2]string{"glados-core", ""}, turnServiceID, "ExecuteForgeTurn", true},
		{"no plugin on either side", [2]string{"", servedSpaceKey}, [2]string{"", servedSpaceKey}, turnServiceID, "ExecuteForgeTurn", true},
		{"empty service", [2]string{"glados-core", servedSpaceKey}, [2]string{"glados-core", servedSpaceKey}, "", "ExecuteForgeTurn", true},
		{"empty method", [2]string{"glados-core", servedSpaceKey}, [2]string{"glados-core", servedSpaceKey}, turnServiceID, "", true},
		{"blank service", [2]string{"glados-core", servedSpaceKey}, [2]string{"glados-core", servedSpaceKey}, " ", "ExecuteForgeTurn", true},
		{"control byte in service", [2]string{"glados-core", servedSpaceKey}, [2]string{"glados-core", servedSpaceKey}, turnServiceID + "\x00", "ExecuteForgeTurn", true},
		{"control byte in method", [2]string{"glados-core", servedSpaceKey}, [2]string{"glados-core", servedSpaceKey}, turnServiceID, "ExecuteForgeTurn\x7f", true},
		{"uninspected attach", [2]string{"glados-core", servedSpaceKey}, [2]string{"glados-core", servedSpaceKey}, resource.SRPCResourceServiceServiceID, "ResourceAttach", true},
	}

	// Require each call to dispatch exactly when the rule admits it.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Make the call through the filter to the plugin's own invoker.
			sink := &servedInvoker{pluginID: tc.serving[0], instanceKey: tc.serving[1]}
			inv := plugin_access.NewFilter(le, nil, plugin_access.WithMode(plugin_access.ModeEnforce))(sink)
			strm := ctxStream{ctx: pluginStreamContext(t, tc.caller[0], tc.caller[1])}
			handled, err := inv.InvokeMethod(tc.serviceID, tc.methodID, strm)
			if !handled || isDenied(err) != tc.wantDenied || (!tc.wantDenied && err != nil) {
				t.Fatalf("handled=%v err=%v, want denied=%v", handled, err, tc.wantDenied)
			}
			if dispatched := sink.calls.Load() == 1; dispatched == tc.wantDenied {
				t.Fatalf("dispatched=%v, want %v", dispatched, !tc.wantDenied)
			}
		})
	}
}

// TestUnservedResourceKeepsUnlistedServiceClosed checks that a Resource the
// host serves admits no unlisted service, whatever the caller.
func TestUnservedResourceKeepsUnlistedServiceClosed(t *testing.T) {
	// Call the GLaDOS turn service on an invoker no plugin serves.
	sink := &countingInvoker{}
	inv := plugin_access.NewFilter(logrus.NewEntry(logrus.New()), nil, plugin_access.WithMode(plugin_access.ModeEnforce))(sink)
	strm := ctxStream{ctx: pluginStreamContext(t, "glados-core", servedSpaceKey)}
	if _, err := inv.InvokeMethod(turnServiceID, "ExecuteForgeTurn", strm); !isDenied(err) {
		t.Fatalf("err=%v, want refusal", err)
	}
	if got := sink.calls.Load(); got != 0 {
		t.Fatalf("dispatched %d calls, want 0", got)
	}
}

// TestPluginServedNestedCallsUseTable checks that a plugin cannot reach a
// host-only method by nesting the call in its own Resource service, as the
// GLaDOS Console would allow by serving both its own service and
// Question.Answer.
func TestPluginServedNestedCallsUseTable(t *testing.T) {
	// Name one nested call per rule.
	logger, hook := test.NewNullLogger()
	cases := []struct {
		name       string
		serviceID  string
		methodID   string
		wantDenied bool
	}{
		{"own unlisted service", "glados.sdk.llmsession.GladosResourceService", "Complete", false},
		{"any-plugin method", plugin_access.QuestionResourceServiceID, "ListQuestions", false},
		{"host-only method", plugin_access.QuestionResourceServiceID, "Answer", true},
		{"empty service", "", "Answer", true},
		{"second Resource service", resource.SRPCResourceServiceServiceID, "ResourceRpc", true},
	}

	// Route each call through a ResourceRpc stream: the init, then the call.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Encode the nested call as the tunnel carries it.
			hook.Reset()
			start, err := srpc.NewCallStartPacket(tc.serviceID, tc.methodID, []byte("request"), false).MarshalVT()
			if err != nil {
				t.Fatal(err)
			}
			strm := &packetStream{
				ctxStream: ctxStream{ctx: pluginStreamContext(t, "glados-core", servedSpaceKey)},
				packets: []*resource.ResourceRpcPacket{
					{Body: &resource.ResourceRpcPacket_Init{Init: &resource.ResourceRpcInit{ResourceId: 1}}},
					{Body: &resource.ResourceRpcPacket_Data{Data: start}},
				},
			}

			// Require the call to reach the handler only when the table admits it.
			sink := &tunnelInvoker{servedInvoker: servedInvoker{pluginID: "glados-core", instanceKey: servedSpaceKey}}
			inv := plugin_access.NewFilter(logrus.NewEntry(logger), nil, plugin_access.WithMode(plugin_access.ModeEnforce))(sink)
			handled, err := inv.InvokeMethod(resource.SRPCResourceServiceServiceID, "ResourceRpc", strm)
			want := 2
			if tc.wantDenied {
				want = 1
			}
			if !handled || isDenied(err) != tc.wantDenied || (!tc.wantDenied && err != nil) {
				t.Fatalf("handled=%v err=%v, want denied=%v", handled, err, tc.wantDenied)
			}
			if sink.packets != want {
				t.Fatalf("handler received %d packets, want %d", sink.packets, want)
			}
		})
	}
}

// _ is a type assertion
var _ plugin_access.PluginServedInvoker = (*servedInvoker)(nil)
