package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// defaultCloudDeleteTimeout bounds anyscale_cloud's Delete when timeouts.delete
// is unset: load balancer teardown plus the DELETE, which the CLI warns can
// take several minutes.
const defaultCloudDeleteTimeout = 30 * time.Minute

// cloudLBPollInterval is how often Delete asks whether the cloud's service
// load balancers are gone. A variable so tests can shorten it.
var cloudLBPollInterval = 10 * time.Second

// cloudLBResendInterval is how often Delete repeats the teardown request while
// it waits. A variable so tests can shorten it.
var cloudLBResendInterval = 60 * time.Second

// cloudLBRequestTimeout bounds one repeat teardown request or one
// get_lb_resource check, so a request that hangs cannot use up the rest of the
// delete timeout. A variable so tests can shorten it.
var cloudLBRequestTimeout = 60 * time.Second

// cloudLBResourceResponse is POST /api/v2/clouds/{id}/get_lb_resource.
type cloudLBResourceResponse struct {
	Result struct {
		IsTerminated bool `json:"is_terminated"`
	} `json:"result"`
}

// errCloudLBTeardownTimeout reports that the cloud's load balancers were still
// present when the delete deadline passed.
var errCloudLBTeardownTimeout = errors.New("the cloud's service load balancers were not torn down in time")

// cloudNeedsLBTeardown reports whether Delete must tear down the cloud's
// service load balancers first. Anyscale
// manages those load balancers only for an AWS or GCP VM cloud. A cloud with
// no resource has none, and the teardown endpoint fails for it.
func cloudNeedsLBTeardown(resources []CloudDeploymentResult) bool {
	if len(resources) == 0 {
		return false
	}
	primary := findDefaultInCloudResources(resources)
	if primary == nil {
		primary = &resources[0]
	}
	switch strings.ToUpper(primary.ComputeStack) {
	case "K8S", "KUBERAY":
		return false
	}
	switch strings.ToUpper(primary.Provider) {
	case "AWS", "GCP":
		return true
	}
	return false
}

// tearDownCloudLoadBalancers removes the cloud's service load balancers before
// the cloud is deleted. PUT /clouds/{id}/state?state=DELETING runs the
// backend's load balancer teardown, with the cloud's own role, and marks the
// cloud DELETING; POST get_lb_resource then reports when they are gone. The
// CLI's delete_cloud does the same before its DELETE.
//
// DELETING cannot be undone. markedDeleting reports whether the state change
// was made, including when the wait for the teardown then fails, so a caller
// can say the cloud is left DELETING.
func tearDownCloudLoadBalancers(ctx context.Context, client *Client, cloudID string) (markedDeleting bool, err error) {
	resources, err := listCloudResources(ctx, client, cloudID)
	if err != nil {
		if isGoneOrForbidden(err) {
			// Already gone, or no longer readable: the DELETE decides.
			return false, nil
		}
		if isHostedCloudResourcesError(err) {
			// An Anyscale-hosted cloud has no resources in the customer's
			// account, so there is no load balancer of theirs to tear down.
			return false, nil
		}
		return false, err
	}
	if !cloudNeedsLBTeardown(resources) {
		return false, nil
	}

	tflog.Info(ctx, "Tearing down the cloud's service load balancers", map[string]any{"cloud_id": cloudID})
	if err := cloudLBTeardownRequest(ctx, client, cloudID); err != nil {
		if isGoneOrForbidden(err) {
			// The cloud went away since the resource listing: the DELETE decides.
			return false, nil
		}
		// The backend's own sentence, not the raw JSON body: a deletion-
		// protected cloud refuses this PUT with a 409 whose detail says what
		// to do (contact support), and that is what the practitioner needs.
		return false, fmt.Errorf("failed to start the load balancer teardown: %s", extractAPIErrorDetail(err))
	}

	// get_lb_resource is a POST, so the client does not retry it. By now the
	// cloud is DELETING, so a single 5xx or dropped connection must not fail
	// the destroy: those keep polling until the deadline. Any other error
	// fails at once.
	path := fmt.Sprintf("/api/v2/clouds/%s/get_lb_resource", cloudID)
	lastSend := time.Now()
	var lastErr error       // last failed get_lb_resource check
	var lastResendErr error // last failed repeated teardown request
	for {
		pollCtx, cancelPoll := context.WithTimeout(ctx, cloudLBRequestTimeout)
		lb, err := DoRequestAndParse[cloudLBResourceResponse](pollCtx, client, "POST", path, nil, http.StatusOK)
		// A check that stalls after its headers hits the per-request timeout
		// in the body read, which is a read error rather than a transport
		// error. Decide from the returned error so a complete HTTP or parse
		// error still fails at once even if the deadline just passed.
		pollTimedOut := errors.Is(err, context.DeadlineExceeded)
		cancelPoll()
		switch {
		case err == nil && lb.Result.IsTerminated:
			return true, nil
		case err != nil && ctx.Err() != nil:
			return true, lbTeardownTimeout(lastErr, lastResendErr)
		case err != nil && !pollTimedOut && !transientLBCheckError(err):
			return true, fmt.Errorf("failed to check the load balancer teardown: %w", err)
		case err != nil:
			tflog.Warn(ctx, "Load balancer teardown check failed; retrying", map[string]any{"cloud_id": cloudID, "error": err.Error()})
			lastErr = err
		case err == nil:
			lastErr = nil
		}

		// Sent again while waiting: a backend reconcile pass that read the
		// cloud before it was marked DELETING can still set the load balancers
		// back to running, and nothing else asks for the teardown again.
		// Bound the repeat by half the time left, so a hung repeat leaves time
		// for one last check and the DELETE; then check again right away.
		if time.Since(lastSend) >= cloudLBResendInterval {
			resendTimeout := cloudLBRepeatTimeout(ctx)
			resendCtx, cancelResend := context.WithTimeout(ctx, resendTimeout)
			err := cloudLBTeardownRequest(resendCtx, client, cloudID)
			// A repeat cut short by the half-time cap and then timed out says
			// nothing about the backend: keep any earlier repeat failure.
			squeezedTimeout := isSqueezedRepeatTimeout(err, resendTimeout)
			cancelResend()
			lastSend = time.Now()
			if err != nil {
				tflog.Warn(ctx, "Load balancer teardown request failed; retrying",
					map[string]any{"cloud_id": cloudID, "error": extractAPIErrorDetail(err)})
				if !squeezedTimeout {
					lastResendErr = err
				}
				if ctx.Err() != nil {
					return true, lbTeardownTimeout(lastErr, lastResendErr)
				}
			} else {
				lastResendErr = nil
			}
			continue
		}

		select {
		case <-ctx.Done():
			return true, lbTeardownTimeout(lastErr, lastResendErr)
		case <-time.After(cloudLBPollInterval):
		}
	}
}

// cloudLBRepeatTimeout bounds one repeat teardown request: the per-request
// timeout, or half the time left before the delete deadline when that is
// smaller, so a hung repeat leaves time for one last check and the DELETE.
func cloudLBRepeatTimeout(ctx context.Context) time.Duration {
	timeout := cloudLBRequestTimeout
	if deadline, ok := ctx.Deadline(); ok {
		if half := time.Until(deadline) / 2; half < timeout {
			timeout = half
		}
	}
	return timeout
}

// isSqueezedRepeatTimeout reports whether err is a repeat failing by timing
// out when the half-time cap cut its timeout below cloudLBRequestTimeout. Such
// a timeout says nothing about the backend.
func isSqueezedRepeatTimeout(err error, timeout time.Duration) bool {
	return timeout < cloudLBRequestTimeout && errors.Is(err, context.DeadlineExceeded)
}

// cloudLBTeardownRequest asks Anyscale to tear down the cloud's service load
// balancers and mark the cloud DELETING (PUT /clouds/{id}/state?state=DELETING).
func cloudLBTeardownRequest(ctx context.Context, client *Client, cloudID string) error {
	_, err := DoRequestRaw(ctx, client, "PUT",
		fmt.Sprintf("/api/v2/clouds/%s/state?state=DELETING", cloudID), nil,
		http.StatusNoContent, http.StatusOK)
	return err
}

// transientLBCheckError reports a get_lb_resource failure worth polling
// through: a 5xx, a 429, or no response at all.
func transientLBCheckError(err error) bool {
	var statusErr *UnexpectedStatusError
	if errors.As(err, &statusErr) {
		return statusErr.StatusCode >= 500 || statusErr.StatusCode == http.StatusTooManyRequests
	}
	// No response at all: the HTTP client's transport error.
	var urlErr *url.Error
	return errors.As(err, &urlErr)
}

// lbTeardownTimeout is errCloudLBTeardownTimeout, with the last failed check
// and the last failed repeated teardown request when there was one.
func lbTeardownTimeout(lastErr, lastResendErr error) error {
	var details []string
	if lastErr != nil {
		details = append(details, "the last check failed: "+extractAPIErrorDetail(lastErr))
	}
	if lastResendErr != nil {
		details = append(details, "the last teardown request failed: "+extractAPIErrorDetail(lastResendErr))
	}
	if len(details) == 0 {
		return errCloudLBTeardownTimeout
	}
	return fmt.Errorf("%w; %s", errCloudLBTeardownTimeout, strings.Join(details, "; "))
}

// addCloudLBTeardownError reports a failed tearDownCloudLoadBalancers. prefix says what was not
// destroyed; stateRmTarget names what to remove from state in the role-gone recovery.
func addCloudLBTeardownError(diags *diag.Diagnostics, prefix, stateRmTarget, cloudID, cloudProvider string, deleteTimeout time.Duration, markedDeleting bool, err error) {
	detail := err.Error()
	if errors.Is(err, errCloudLBTeardownTimeout) {
		// The provider cannot tell a slow teardown from one that can never finish, so the
		// message covers both. Anyscale tears the load balancers down with the cloud's
		// control-plane identity; once it or its permissions are removed, get_lb_resource
		// never reports them gone, even after they are removed by hand.
		identity, leftovers := "IAM role or service account", "load balancer resources in your cloud account"
		switch cloudProvider {
		case "AWS":
			identity = "IAM role"
			leftovers = "load balancer, target groups and ACM certificate in AWS, all carrying the anyscale-cloud-id tag with the cloud ID (names are truncated, so don't rely on them)"
		case "GCP":
			identity = "service account"
			leftovers = "firewall rule, forwarding rule, HTTP or HTTPS proxy, certificate map entry, certificate, certificate map, DNS authorization, URL map, backend services, health checks, and instance groups or network endpoint groups in your GCP project, in that order (every name includes the last five characters of the cloud ID in lowercase, and the default resources and certificate names also include the whole cloud ID in lowercase with underscores as hyphens; check each one belongs to this cloud before deleting it)"
		}
		detail = fmt.Sprintf("%s (timeouts.delete = %s). "+
			"Run terraform destroy again: it repeats the teardown request and waits again. "+
			"If services are still running in the cloud, terminate them first, because Anyscale keeps their load balancer up. "+
			"If the teardown needs longer, raise timeouts.delete. "+
			"None of this helps if the cloud's control-plane %s or its permissions were already removed, "+
			"because Anyscale uses it to remove the load balancers. "+
			"In that case, delete these resources yourself: the cloud's %s. "+
			"Check that they are gone, run terraform state rm on %s, "+
			"then delete the cloud with anyscale cloud delete --cloud-id %s, which runs the same check "+
			"for up to 15 minutes before offering to delete the cloud anyway. "+
			"If the identity is still in place and a second destroy also times out, contact Anyscale support with the cloud ID. "+
			"See \"Deleting a cloud\" in the provider's Cloud Resources guide.", detail, deleteTimeout, identity, leftovers, stateRmTarget, cloudID)
	} else {
		detail += ". Run terraform destroy again once the error above is resolved."
	}
	if markedDeleting {
		detail += " The cloud is already marked DELETING, which cannot be undone."
	}
	diags.AddError("Cloud Load Balancer Teardown Failed", fmt.Sprintf("%s: %s", prefix, detail))
}

// addCloudDeleteError reports a DELETE that failed after a completed load
// balancer teardown (markedDeleting) or with none needed. After the teardown
// the cloud is DELETING for good, so the message says what that leaves and how
// to finish.
func addCloudDeleteError(diags *diag.Diagnostics, cloudID string, markedDeleting bool, err error) {
	AddAPIError(diags, "delete cloud "+cloudID, err)
	if !markedDeleting {
		return
	}
	extra := "The cloud's service load balancers were already removed and the cloud is marked DELETING, which cannot be undone."
	if isHTTPStatus(err, http.StatusConflict) {
		extra += " Terminate any clusters named above or still running in the cloud, then run terraform destroy again."
	} else {
		extra += " Run terraform destroy again to finish deleting it."
	}
	diags.AddError("Cloud Left In DELETING State", extra)
}
