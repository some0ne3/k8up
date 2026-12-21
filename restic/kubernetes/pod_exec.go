package kubernetes

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/firepear/qsplit/v2"
	"github.com/go-logr/logr"
	apiv1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/remotecommand"

	"github.com/k8up-io/k8up/v2/restic/cfg"
	"github.com/k8up-io/k8up/v2/restic/logging"
)

type ExecData struct {
	Reader *os.File
}

// PodExec sends the command to the specified pod
// and returns a bytes buffer with the stdout
func PodExec(pod BackupPod, log logr.Logger) (*ExecData, error) {
	execLogger := log.WithName("k8sExec")
	config, _ := getClientConfig()
	k8sclient, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("can't create k8s for exec: %w", err)
	}

	req := k8sclient.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(pod.PodName).
		Namespace(pod.Namespace).
		SubResource("exec")
	scheme := runtime.NewScheme()
	if err := apiv1.AddToScheme(scheme); err != nil {
		return nil, fmt.Errorf("can't add runtime scheme: %w", err)
	}

	command := qsplit.ToStrings([]byte(pod.Command))
	execLogger.Info("executing command", "command", strings.Join(command, ", "), "namespace", pod.Namespace, "pod", pod.PodName)
	parameterCodec := runtime.NewParameterCodec(scheme)
	req.VersionedParams(&apiv1.PodExecOptions{
		Command:   command,
		Container: pod.ContainerName,
		Stdin:     false,
		Stdout:    true,
		Stderr:    true,
		TTY:       false,
	}, parameterCodec)

	exec, err := remotecommand.NewWebSocketExecutor(config, "GET", req.URL().String())
	if err != nil {
		return nil, err
	}

	if cfg.Config.InsecureAllowPodExecSPDYFallback {
		spdyExec, err := remotecommand.NewSPDYExecutor(config, "POST", req.URL())
		if err != nil {
			return nil, err
		}

		exec, err = remotecommand.NewFallbackExecutor(exec, spdyExec, func(err error) bool {
			if httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err) {
				execLogger.Info("cannot upgrade to websocket, falling back to SPDY streaming")
				return true
			}

			return false
		})
		if err != nil {
			return nil, err
		}
	}

	// Spool the whole stream to disk before restic reads it. Piped straight
	// into restic, the websocket read loop blocks while restic is still loading
	// the repo index (minutes on slow backends), so it can't answer heartbeats
	// and the stream dies after ~60s for any dump bigger than the pipe buffers.
	// ponytail: needs free space in /tmp for the full dump.
	spool, err := os.CreateTemp("", "k8up-exec-")
	if err != nil {
		return nil, fmt.Errorf("can't create spool file: %w", err)
	}
	_ = os.Remove(spool.Name()) // freed once the fd is closed

	err = exec.StreamWithContext(context.Background(), remotecommand.StreamOptions{
		Stdin:  nil,
		Stdout: spool,
		Stderr: logging.NewErrorWriter(log.WithName(pod.PodName)),
		Tty:    false,
	})
	if err != nil {
		spool.Close()
		execLogger.Error(err, "streaming data failed", "namespace", pod.Namespace, "pod", pod.PodName)
		return nil, err
	}
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		spool.Close()
		return nil, err
	}

	return &ExecData{Reader: spool}, nil
}
