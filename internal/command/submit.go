package command

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/YgorPerez/devq/internal/assets"
	"github.com/YgorPerez/devq/internal/clock"
	"github.com/YgorPerez/devq/internal/preflight"
	"github.com/YgorPerez/devq/internal/request"
)

func submit(e env, args []string) error {
	return inspectSubmission(e, args, "submit")
}

func validate(e env, args []string) error {
	return inspectSubmission(e, args, "validate")
}

func planRequest(e env, args []string) error { return inspectSubmission(e, args, "plan") }

func capabilities(e env, args []string) error {
	flags := newFlags()
	flags.Bool("json", true, "")
	if _, err := parse(flags, args); err != nil {
		return err
	}
	inv, err := preflight.Load()
	if err != nil {
		return err
	}
	now, err := clock.Now()
	if err != nil {
		return err
	}
	return e.printJSON(inv.Evaluate(request.Spec{}, now))
}

func inspectSubmission(e env, args []string, mode string) error {
	enqueue := mode == "submit"
	flags := newFlags()
	if !enqueue {
		flags.Bool("json", true, "")
	}
	var paths []string
	flags.Func("file", "", func(path string) error { paths = append(paths, path); return nil })
	pos, err := parse(flags, args, "the request file, or - for stdin")
	if err != nil {
		return err
	}
	builds, attached, apks, err := checkBuilds(paths)
	if err != nil {
		return usageError("%v", err)
	}
	data, err := e.input(pos[0])
	if err != nil {
		return err
	}
	spec, err := request.Parse(data, apks...)
	if err != nil {
		return exitError{exitUsage, err.Error()}
	}
	var problems request.Problems
	if words := strings.Fields(spec.Script); len(words) > 0 {
		name := strings.TrimPrefix(words[0], "./")
		if !slices.ContainsFunc(builds, func(b assets.Build) bool { return slices.Contains(b.Scripts, name) }) {
			problems = append(problems, fmt.Sprintf("script: %q is missing: attach it with --file, by itself or in a .zip, and begin with its name", words[0]))
		}
	}
	if (!enqueue || spec.Requirements != nil) && spec.Build.APK != "" {
		if len(apks) == 0 {
			problems = append(problems, "build.apk_sha256: attach the APK with --file for offline validation")
		}
		if spec.Requirements == nil {
			spec.Requirements = &request.Requirements{}
		}
		for _, b := range builds {
			if b.APK() && b.SHA256 == spec.Build.APK {
				if err := b.Verify(spec.Requirements); err != nil {
					return usageError("%v", err)
				}
			}
		}
	}

	if len(problems) > 0 {
		return exitError{exitUsage, problems.Error()}
	}
	var plan preflight.Plan
	if !enqueue || spec.Requirements != nil {
		inv, err := preflight.Load()
		if err != nil {
			return err
		}
		now, err := clock.Now()
		if err != nil {
			return err
		}
		plan = inv.Evaluate(spec, now)
		if mode == "plan" {
			return e.printJSON(plan)
		}
		if err := plan.Require(spec.Pool() != nil, enqueue && inv.Enabled); err != nil {
			return usageError("%v", err)
		}
		if enqueue && !inv.Enabled {
			return usageError("requirements need upgraded keepers: enable preflight only after rollout")
		}
	}
	if !enqueue {
		return e.printJSON(struct {
			Build        request.Build         `json:"build"`
			Requirements *request.Requirements `json:"requirements,omitempty"`
			Targets      preflight.Plan        `json:"targets"`
		}{spec.Build, spec.Requirements, plan})
	}

	from, err := thisMachine()
	if err != nil {
		return err
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	// complete returns every file of the request, or refuses it when the queue
	// lacks something that it names.
	complete := func(q *queue) ([]request.File, error) {
		var problems request.Problems
		if spec.Follows != 0 {
			if _, err := q.Get(spec.Follows); err != nil {
				problems = append(problems, "follows: "+err.Error())
			}
		}
		all := slices.Clone(attached)
		if apk := spec.Build.APK; apk != "" && !slices.Contains(apks, apk) {
			f, ok := broughtByAnother(q, apk)
			if !ok {
				problems = append(problems, fmt.Sprintf("build.apk_sha256: the APK %s is missing: attach it with --file, as no open request brings it", apk))
			}
			all = append(all, f)
		}
		if len(problems) > 0 {
			return nil, exitError{exitUsage, problems.Error()}
		}
		if err := request.CheckFiles(all); err != nil {
			return nil, usageError("%v", err)
		}
		return all, nil
	}
	put := func(string) error { return nil }
	if len(builds) > 0 {
		q, err := o.load() // before a long upload
		if err != nil {
			return err
		}
		if _, err := complete(q); err != nil {
			return err
		}
		if err := refuseResults(q, builds); err != nil {
			return err
		}
		stored, err := assets.Open()
		if err != nil {
			return err
		}
		put = func(failure string) error {
			for _, b := range builds {
				if err := stored.Put(b); err != nil {
					return transferError(fmt.Errorf("%s was not sent, %s: %w", b.Name, failure, err))
				}
			}
			return nil
		}
		if err := put("nothing was queued, submit it again"); err != nil {
			return err
		}
	}

	var r *request.Request
	err = o.change("Submit a request for "+spec.Device, func(q *queue) error {
		all, err := complete(q)
		if err != nil {
			return err
		}
		r = q.Add(spec, q.now)
		r.From, r.Files = from, all
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintln(e.stdout, r.ID)
	// A clean-up may have deleted the files before the request was there to need them.
	if err := put(fmt.Sprintf("but request %d is queued: cancel it and submit it again", r.ID)); err != nil {
		return err
	}
	fmt.Fprintf(e.stderr, "Queued for %s. Get the result with: devq wait %d\n", spec.Device, r.ID)
	return nil
}

// checkBuilds reads the files to attach and refuses what must not go to GitHub.
func checkBuilds(paths []string) (builds []assets.Build, attached []request.File, apks []string, err error) {
	for _, path := range paths {
		b, err := assets.Check(path)
		if err != nil {
			return nil, nil, nil, err
		}
		builds, attached = append(builds, b), append(attached, b.File)
		if b.APK() {
			apks = append(apks, b.SHA256)
		}
	}
	return builds, attached, apks, request.CheckFiles(attached)
}

// refuseResults keeps the recordings and logs that a request returned off
// GitHub, whatever they are called by now.
func refuseResults(q *queue, builds []assets.Build) error {
	for _, r := range q.Requests {
		for _, f := range r.ResultFiles {
			for _, b := range builds {
				if slices.Contains(b.Contents, f.SHA256) {
					return usageError("%s holds %s of the result of request %d: recordings and logs never go to GitHub", b.Name, f.Name, r.ID)
				}
			}
		}
	}
	return nil
}

// broughtByAnother finds an APK that another open request brought, so that it
// stays until both are closed.
func broughtByAnother(q *queue, apk string) (request.File, bool) {
	for _, r := range q.Requests {
		i := slices.IndexFunc(r.Files, func(f request.File) bool { return f.SHA256 == apk })
		if i >= 0 && !r.State.Closed() {
			f := r.Files[i]
			f.Name = apk[:12] + ".apk"
			return f, true
		}
	}
	return request.File{}, false
}

// transferError gives a broken connection its exit code.
func transferError(err error) error {
	var broken assets.Unreachable
	if errors.As(err, &broken) {
		return exitError{exitUnreachable, err.Error()}
	}
	return err
}
