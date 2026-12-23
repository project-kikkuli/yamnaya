package cli

import (
	"fmt"
	"io"
	"slices"
	"sort"
	"time"

	"github.com/spf13/cobra"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

func ownerHostCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   "owner-host [host|@nickname|self|none]",
		Short: "Show or set the host the owner sits at, which raises the owner's done and stuck notifications",
		Long: "owner-host names the host the owner sits at. self makes it this host: its ym serve raises the owner's notifications, " +
			"to every target ym notify sets. A host names another host this one trades relays with: this host then relays its " +
			"notifications there. none forgets the setting: the owner then sits at the host that carries this one's relays, or here " +
			"when none does.",
		Args: cobra.MaximumNArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			st, out := e.core.Store, cmd.OutOrStdout()
			if len(args) == 1 {
				var err error
				switch ref := args[0]; ref {
				case "self":
					err = st.SetOwnerHost("")
				case "none":
					err = st.ClearOwnerHost()
				default:
					var host string
					if host, err = ownerTarget(e.core, ref); err == nil {
						err = st.SetOwnerHost(host)
					}
				}
				if err != nil {
					return err
				}
			}
			fmt.Fprintln(out, ownerLine(e.core))
			fmt.Fprintln(out, ownerRefLine(e.core))
			return nil
		}),
	}
}

// ownerTarget is the host ref names among the hosts this one trades relays with.
func ownerTarget(c *core.Core, ref string) (string, error) {
	if ref == c.SelfName() {
		return "", nil
	}
	if host, err := c.Store.ResolveHost(ref); err == nil {
		return host, nil
	}
	self, err := c.Store.RelaySelf()
	if err != nil {
		return "", err
	}
	if ref == self.Courier || slices.Contains(self.Peers, ref) {
		return ref, nil
	}
	return "", fmt.Errorf("ym trades no relays with %s: run ym remote %s once from here, or name a host that carries this one's relays", ref, ref)
}

// ownerLine says where the owner sits and why.
func ownerLine(c *core.Core) string {
	host, set, err := c.Store.OwnerHost()
	at := c.OwnerAt()
	switch {
	case err != nil:
		return "owner host: " + err.Error()
	case set && at == "":
		return "the owner sits here (ym owner-host self): this host raises the owner's notifications"
	case set:
		return fmt.Sprintf("the owner sits at %s (ym owner-host %s): this host's notifications go there", host, host)
	case at != "":
		return fmt.Sprintf("the owner sits at %s, which carries this host's relays; ym owner-host sets it", at)
	}
	return "the owner sits here, as no host carries this one's relays; ym owner-host sets it"
}

// ownerRefLine says where --host owner starts work.
func ownerRefLine(c *core.Core) string {
	if at := c.OwnerAt(); at != "" {
		return "--host " + core.OwnerRef + " starts work on " + at
	}
	return "--host " + core.OwnerRef + " starts work here, on " + c.SelfName()
}

// printVersions says which ym build each host this one trades relays with runs, and how the last push of this one's went.
func printVersions(c *core.Core, w io.Writer) error {
	versions, err := c.Store.HostVersions()
	if err != nil || len(versions) == 0 {
		return err
	}
	mine := sourceVersion()
	hosts := make([]string, 0, len(versions))
	for h := range versions {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	for _, h := range hosts {
		v := versions[h]
		runs := v.Version
		switch {
		case v.Seen.IsZero():
			runs = "an unknown build"
		case runs == "":
			runs = "a build too old to name itself"
		case runs == mine:
			runs += ", same as here"
		}
		if !v.Built.IsZero() {
			runs += ", from a commit of " + v.Built.UTC().Format(time.RFC3339)
		}
		line := fmt.Sprintf("%s runs ym %s (this host %s)", h, runs, mine)
		if !v.Seen.IsZero() {
			line += "; heard " + v.Seen.Local().Format(time.DateTime)
		}
		if !v.Pushed.IsZero() {
			line += fmt.Sprintf("; pushed %s at %s", v.PushedVersion, v.Pushed.Local().Format(time.DateTime))
			if v.PushError != "" {
				line += ", failed: " + oneLine(v.PushError)
			}
		}
		fmt.Fprintln(w, line)
	}
	return nil
}
