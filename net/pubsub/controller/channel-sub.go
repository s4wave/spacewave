package pubsub_controller

import (
	"context"

	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/backoff"
	"github.com/s4wave/spacewave/net/pubsub"
)

// resolveBuildChannelSub is the BuildChannelSubscription resolver.
type resolveBuildChannelSub struct {
	ctx context.Context
	c   *Controller
	di  directive.Instance
	d   pubsub.BuildChannelSubscription

	// relPrev releases the subscription of the previous Resolve call, if any.
	relPrev func()
}

// emittedSubscription is a wrapped subscription with proxied calls.
type emittedSubscription struct {
	pubsub.Subscription
	relFunc func()
}

// Release releases the subscription handle, clearing the handlers.
func (e *emittedSubscription) Release() {
	if e.relFunc != nil {
		e.relFunc()
	}
}

// resolveBuildChannelSub resolves building a channel subscription.
func (c *Controller) resolveBuildChannelSub(
	ctx context.Context,
	di directive.Instance,
	d pubsub.BuildChannelSubscription,
) ([]directive.Resolver, error) {
	// accept directive always
	backoffConf := &backoff.Backoff{
		BackoffKind: backoff.BackoffKind_BackoffKind_EXPONENTIAL,
		Exponential: &backoff.Exponential{
			MaxInterval:         5000,
			RandomizationFactor: 0.1,
		},
	}
	return directive.R(directive.NewRetryResolver(c.le, &resolveBuildChannelSub{
		ctx: ctx,
		c:   c,
		di:  di,
		d:   d,
	}, backoffConf.Construct()), nil)
}

// Resolve resolves the values, emitting them to the handler.
// The resolver may be canceled and restarted multiple times.
// Any fatal error resolving the value is returned.
// The resolver will not be retried after returning an error.
// Values will be maintained from the previous call.
func (r *resolveBuildChannelSub) Resolve(
	ctx context.Context,
	handler directive.ResolverHandler,
) error {
	// Release the subscription a previous call published.
	handler.ClearValues()
	if r.relPrev != nil {
		r.relPrev()
		r.relPrev = nil
	}

	// Wait for the PubSub that will carry the subscription.
	ps, err := r.c.GetPubSub(ctx)
	if err != nil {
		return err
	}

	// Subscribe the requested peer key to the PubSub channel.
	le := r.c.le.WithField("channel-id", r.d.BuildChannelSubscriptionChannelID())
	le.Debug("adding subscription to channel")
	sub, err := ps.AddSubscription(r.ctx, r.d.BuildChannelSubscriptionPrivKey(), r.d.BuildChannelSubscriptionChannelID())
	if err != nil {
		le.WithError(err).Warn("unable to add subscription to channel")
		return err
	}
	le.Info("successfully added subscription to channel")

	// Publish the subscription with cleanup for removal and directive disposal.
	var valueID uint32
	var accepted bool
	var val pubsub.BuildChannelSubscriptionValue = &emittedSubscription{
		Subscription: sub,
		relFunc: func() {
			_, _ = handler.RemoveValue(valueID)
			sub.Release()
		},
	}
	valueID, accepted = handler.AddValue(val)
	if !accepted {
		val.Release()
		return nil
	}
	relDispose := r.di.AddDisposeCallback(val.Release)
	r.relPrev = func() {
		relDispose()
		val.Release()
	}
	return nil
}

// _ is a type assertion
var _ pubsub.Subscription = (*emittedSubscription)(nil)

// _ is a type assertion
var _ directive.Resolver = (*resolveBuildChannelSub)(nil)
