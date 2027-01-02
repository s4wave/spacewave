package identity_domain_controller

import (
	"context"

	"github.com/aperturerobotics/controllerbus/directive"
	identity "github.com/s4wave/spacewave/identity"
	"github.com/sirupsen/logrus"
)

// selectEntityResolver resolves select entity directives.
type selectEntityResolver struct {
	c   *Controller
	ctx context.Context
	dir identity.SelectIdentityEntity
}

// Resolve resolves the values, emitting them to the handler.
// The resolver may be canceled and restarted multiple times.
// Any fatal error resolving the value is returned.
// The resolver will not be retried after returning an error.
// Values will be maintained from the previous call.
func (o *selectEntityResolver) Resolve(ctx context.Context, handler directive.ResolverHandler) error {
	// Collect the entity ID requested by the user.
	purpose := o.dir.SelectIdentityEntityPurpose()
	domainID := o.dir.SelectIdentityEntityDomainID()
	prevErr := o.dir.SelectIdentityEntityPrevError()

	// Ask the user to select an entity in the requested domain.
	entityID, err := identity.ExSelectEntityId(ctx, o.c.bus, purpose, domainID, prevErr)
	if err != nil {
		return err
	}

	// Return an empty selection when the user provided no entity ID.
	if entityID == "" {
		o.c.le.Info("user provided empty entity id")
		handler.AddValue(identity.SelectIdentityEntityValue(nil))
		return nil
	}

	// Resolve the entity through the directive bus.
	le := o.c.le.
		WithField("entity-id", entityID).
		WithField("domain-id", domainID)
	le.Info("looking up entity")
	v1, err := identity.ExIdentityLookupEntity(ctx, o.c.bus, domainID, entityID)
	if err != nil {
		return err
	}

	// Return the domain lookup error when the entity lookup completed.
	if v1 == nil {
		le.Warn("entity lookup returned empty result")
		handler.AddValue(identity.SelectIdentityEntityValue(nil))
		return nil
	}
	if !v1.IsNotFound() {
		if err := v1.GetError(); err != nil {
			le.WithError(err).Error("entity lookup failed")
			return err
		}
	}

	// Verify the selected entity and report its keypairs or absence.
	val := v1.GetEntity()
	if val == nil || v1.IsNotFound() {
		le.WithError(err).Warn("entity lookup returned not found")
	} else {
		// Verify the returned entity keypair signatures.
		kps, err := val.UnmarshalVerifyKeypairs()
		if err != nil {
			le.WithError(err).Error("entity lookup returned invalid entity")
			return err
		}

		// Report the verified entity identity and keypair count.
		le.WithFields(logrus.Fields{
			"entity-uuid":     val.GetEntityUuid(),
			"entity-epoch":    val.GetEpoch(),
			"entity-keypairs": len(kps),
		}).Info("retrieved entity")
	}

	// Deliver the selected entity value.
	handler.AddValue(val)
	return nil
}

// resolveSelectEntity returns a resolver for selecting an entity.
func (c *Controller) resolveSelectEntity(
	ctx context.Context,
	di directive.Instance,
	dir identity.SelectIdentityEntity,
) (directive.Resolver, error) {
	domainID := dir.SelectIdentityEntityDomainID()
	if c.domainInfo.GetDomainId() != domainID {
		return nil, nil
	}

	// Return the entity selection resolver.
	return &selectEntityResolver{c: c, ctx: ctx, dir: dir}, nil
}
