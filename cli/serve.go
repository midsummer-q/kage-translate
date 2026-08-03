package cli

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func newServeCmd() *cobra.Command {
	var addr string
	cmd := &cobra.Command{
		Use:   "serve [dir]",
		Short: "Preview a cloned folder in your browser",
		Long: "serve runs a local static file server over a cloned folder so you can click\n" +
			"through the mirror exactly as a visitor would. With no dir it serves the\n" +
			"current directory.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			return runServe(cmd.Context(), dir, addr)
		},
	}
	cmd.Flags().StringVarP(&addr, "addr", "a", "127.0.0.1:8800", "address to listen on")
	return cmd
}

func runServe(ctx context.Context, dir, addr string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("cannot serve %q: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%q is not a directory", dir)
	}
	abs, _ := filepath.Abs(dir)

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("cannot listen on %s: %w", addr, err)
	}

	srv := &http.Server{Handler: publicMirrorHandler(http.Dir(abs))}
	fmt.Fprintln(os.Stderr, styleTitle.Render("kage serve")+" "+styleDim.Render(abs))
	fmt.Fprintln(os.Stderr, "  open "+styleAccent.Render("http://"+ln.Addr().String()))
	fmt.Fprintln(os.Stderr, styleDim.Render("  press Ctrl-C to stop"))

	srvErr := make(chan error, 1)
	go func() { srvErr <- srv.Serve(ln) }()

	select {
	case err := <-srvErr:
		if err != nil && err != http.ErrServerClosed {
			return err
		}
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			_ = srv.Close()
		}
		if err := <-srvErr; err != nil && err != http.ErrServerClosed {
			return err
		}
	}
	return nil
}

// publicMirrorHandler serves only files intended for a published mirror. The
// adaptive workflow keeps source captures, model responses, and diagnostics in
// a top-level .kage directory; that directory must never become reachable from
// a local preview, including through alternate case, cleaned paths, or a
// symlink below an http.Dir root. Existing _kage assets remain public for
// legacy mirrors.
func publicMirrorHandler(root http.FileSystem) http.Handler {
	files := http.FileServer(root)
	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if privateMirrorRequest(root, request.URL.Path) || privateMirrorRequest(root, request.URL.RawPath) {
			http.NotFound(w, request)
			return
		}
		files.ServeHTTP(w, request)
	})
}

func privateMirrorRequest(root http.FileSystem, rawPath string) bool {
	if rawPath == "" {
		return false
	}
	decoded, err := url.PathUnescape(rawPath)
	if err != nil {
		return true
	}
	clean := path.Clean("/" + strings.ReplaceAll(decoded, `\`, "/"))
	parts := strings.Split(strings.TrimPrefix(clean, "/"), "/")
	if privateMirrorURLParts(parts) {
		return true
	}
	dir, ok := root.(http.Dir)
	return ok && resolvesInsidePrivateMirror(string(dir), clean)
}

func privateMirrorURLParts(parts []string) bool {
	if len(parts) == 0 {
		return false
	}
	if strings.EqualFold(parts[0], ".kage") {
		return true
	}
	return len(parts) > 1 && strings.EqualFold(parts[0], "_kage") && strings.EqualFold(parts[1], "translate")
}

func resolvesInsidePrivateMirror(root, cleanURLPath string) bool {
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	target, err := filepath.EvalSymlinks(filepath.Join(base, filepath.FromSlash(strings.TrimPrefix(cleanURLPath, "/"))))
	if err != nil {
		return false
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return false
	}
	for _, privateRoot := range privateMirrorRoots(base, entries) {
		if pathInside(target, privateRoot) {
			return true
		}
	}
	return false
}

func privateMirrorRoots(base string, entries []os.DirEntry) []string {
	roots := make([]string, 0, 2)
	for _, entry := range entries {
		entryPath := filepath.Join(base, entry.Name())
		if strings.EqualFold(entry.Name(), ".kage") {
			if resolved, err := filepath.EvalSymlinks(entryPath); err == nil {
				roots = append(roots, resolved)
			}
			continue
		}
		if !strings.EqualFold(entry.Name(), "_kage") {
			continue
		}
		resolved, err := filepath.EvalSymlinks(entryPath)
		if err != nil {
			continue
		}
		children, err := os.ReadDir(resolved)
		if err != nil {
			continue
		}
		for _, child := range children {
			if strings.EqualFold(child.Name(), "translate") {
				if privateRoot, err := filepath.EvalSymlinks(filepath.Join(resolved, child.Name())); err == nil {
					roots = append(roots, privateRoot)
				}
			}
		}
	}
	return roots
}

func pathInside(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
