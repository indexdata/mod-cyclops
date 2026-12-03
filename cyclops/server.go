package cyclops

import "errors"
import "fmt"
import "net/http"
import "time"
import "runtime/debug"
import "github.com/go-chi/chi/v5"
import "github.com/MikeTaylor/catlogger"
import "github.com/indexdata/ccms"

type HTTPError struct {
	status  int
	message string
}

func (m *HTTPError) Error() string {
	return m.message
}

// CCMSClient is the subset of *ccms.Client that the server depends on. Keeping
// it as an interface lets tests substitute a fake CCMS implementation.
type CCMSClient interface {
	Send(command string) (*ccms.Response, error)
}

type ModCyclopsServer struct {
	logger     *catlogger.Logger
	ccmsClient CCMSClient
	httpServer http.Server
}

func MakeModCyclopsServer(logger *catlogger.Logger, ccmsClient CCMSClient, root string, timeout int) *ModCyclopsServer {
	r := chi.NewRouter()
	var server = ModCyclopsServer{
		logger:     logger,
		ccmsClient: ccmsClient,
		httpServer: http.Server{
			ReadTimeout:  time.Duration(timeout) * time.Second,
			WriteTimeout: time.Duration(timeout) * time.Second,
			Handler:      r,
		},
	}

	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			server.Log("path", req.Method, req.URL.Path)
			next.ServeHTTP(w, req)
		})
	})

	fs := http.FileServer(http.Dir(root + "/htdocs"))
	r.Get("/", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintln(w, `<a href="/htdocs/">Static area</a>`)
	})
	r.Handle("/htdocs/*", http.StripPrefix("/htdocs/", fs))
	r.Handle("/favicon.ico", fs)
	r.Get("/admin/health", func(w http.ResponseWriter, req *http.Request) {
		_, _ = fmt.Fprintln(w, "Behold! I live!!")
	})
	r.Get("/cyclops/version", func(w http.ResponseWriter, req *http.Request) {
		info, _ := debug.ReadBuildInfo()
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				_, _ = fmt.Fprintln(w, setting.Value)
			}
		}
	})
	r.Get("/cyclops/ccms-version", server.handler(server.handleShowVersion, "show version"))
	r.Get("/cyclops/tags", server.handler(server.handleShowTags, "show tags"))
	r.Post("/cyclops/tags", server.handler(server.handleDefineTag, "define tag"))
	r.Get("/cyclops/filters", server.handler(server.handleShowFilters, "show filters"))
	r.Post("/cyclops/filters", server.handler(server.handleCreateFilter, "create filter"))
	r.Delete("/cyclops/filters/{filterId}", server.handler(server.handleDeleteFilter, "delete filter"))
	r.Get("/cyclops/sets", server.handler(server.handleShowSets, "show sets"))
	r.Post("/cyclops/sets", server.handler(server.handleCreateSet, "create set"))
	r.Get("/cyclops/sets/{setName}", server.handler(server.handleRetrieve, "retrieve"))
	r.Delete("/cyclops/sets/{setName}", server.handler(server.handleDropSet, "drop set"))
	r.Put("/cyclops/sets/{setName}", server.handler(server.handleAlterSet, "alter set"))
	r.Post("/cyclops/sets/{setName}/add", server.handler(server.handleAddObjects, "add objects"))
	r.Post("/cyclops/sets/{setName}/remove", server.handler(server.handleRemoveObjects, "remove objects"))
	r.Post("/cyclops/sets/{setName}/tags/{tagName}", server.handler(server.handleAddRemoveTags, "add/remove tags"))
	r.Post("/cyclops/sets/{setName}/batch", server.handler(server.handleBatchUpdate, "batch update"))
	r.Post("/cyclops/sets/{setName}/{recordId}", server.handler(server.handleUpdateRecord, "update record"))
	r.Get("/cyclops/projects", server.handler(server.handleShowProjects, "show projects"))
	r.Get("/cyclops/projects/{projectId}", server.handler(server.handleFetchProject, "fetch project"))
	r.Post("/cyclops/projects", server.handler(server.handleCreateProject, "create project"))
	r.Delete("/cyclops/projects/{projectId}", server.handler(server.handleDeleteProject, "delete project"))
	r.Put("/cyclops/projects/{projectId}", server.handler(server.handleUpdateProject, "update project"))
	r.Get("/cyclops/projects/{projectId}/sets", server.handler(server.handleShowSetsInProject, "show sets in project"))
	r.Get("/cyclops/funds", server.handler(server.handleShowFunds, "show funds"))
	r.Post("/cyclops/funds", server.handler(server.handleCreateFund, "create fund"))
	r.Get("/cyclops/funds/{fundId}", server.handler(server.handleFetchFund, "fetch fund"))
	r.Put("/cyclops/funds/{fundId}", server.handler(server.handleUpdateFund, "update fund"))
	r.Delete("/cyclops/funds/{fundId}", server.handler(server.handleDeleteFund, "delete fund"))
	r.Get("/cyclops/tracks", server.handler(server.handleShowTracks, "show tracks"))
	r.Post("/cyclops/tracks", server.handler(server.handleCreateTrack, "create track"))
	r.Get("/cyclops/tracks/{trackId}", server.handler(server.handleFetchTrack, "fetch track"))
	r.Put("/cyclops/tracks/{trackId}", server.handler(server.handleUpdateTrack, "update track"))
	r.Delete("/cyclops/tracks/{trackId}", server.handler(server.handleDeleteTrack, "delete track"))
	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		status := http.StatusNotFound
		message := http.StatusText(status)
		w.WriteHeader(status)
		_, _ = fmt.Fprintln(w, message)
		server.Log("error", fmt.Sprintf("%s %s: %d %s", req.Method, req.RequestURI, status, message))
	})

	return &server
}

func (server *ModCyclopsServer) Log(cat string, args ...string) {
	server.logger.Log(cat, args...)
}

func (server *ModCyclopsServer) Launch(host string, port int) error {
	hostspec := host + ":" + fmt.Sprint(port)
	server.httpServer.Addr = hostspec
	server.Log("listen", "listening on", hostspec)
	err := server.httpServer.ListenAndServe()
	server.Log("listen", "finished listening on", hostspec)
	return err
}

type handlerFn func(w http.ResponseWriter, req *http.Request, caption string) error

// handler adapts a handlerFn into an http.HandlerFunc for route registration.
func (server *ModCyclopsServer) handler(f handlerFn, caption string) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		server.runWithErrorHandling(w, req, f, caption)
	}
}

func (server *ModCyclopsServer) runWithErrorHandling(w http.ResponseWriter, req *http.Request, f handlerFn, caption string) {
	sent, err := server.respondWithDummy(w, caption)
	if sent {
		return
	} else if err != nil {
		err = fmt.Errorf("could not make dummy response: %w", err)
	} else {
		err = f(w, req, caption)
	}

	if err != nil {
		// Use errors.As rather than a type assertion: handlers wrap the
		// errors they return for context, so the *HTTPError carrying the
		// status is usually not the outermost error.
		status := http.StatusInternalServerError
		var httpErr *HTTPError
		if errors.As(err, &httpErr) {
			status = httpErr.status
		}
		w.WriteHeader(status)
		_, _ = fmt.Fprintln(w, err.Error())
		message := http.StatusText(status)
		server.Log("error", fmt.Sprintf("%s %s: %d %s: %s", req.Method, req.RequestURI, status, message, err.Error()))
	}
}
