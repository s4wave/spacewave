---
title: ObjectTypes, Viewers, and Wizards
section: objects
order: 1
summary: Register a new kind of object, choose which viewer opens it, and let users create it from a wizard.
---

When someone creates an object with a wizard, the object goes into the
Space's World, a database of typed objects. The wizard handles setup. A
viewer opens the object so the user can work with it.

To give the viewer access to the data, register an ObjectType. It turns the
object's key into a typed resource for reads and writes. Spacewave also uses
the ObjectType's label, icon and visibility settings in object lists.

## Register an ObjectType

The Go registry resolves built-in ObjectTypes. To register a plugin type, call
`ObjectTypeRegistryResource.RegisterObjectType` with the plugin ID and a
unique type ID containing `/`. The registry rejects duplicate type IDs.

The type will remain registered for as long as you keep the resource
returned by `ObjectTypeRegistryResource.RegisterObjectType`. Releasing the
resource will unregister the type.

The bridge controller forwards lookups for a plugin's types back to that
plugin. Each registration can set a display name, a description, an icon, and
whether the type is hidden or internal.

## How a viewer is chosen

The app installs base viewers first, then product viewers, then viewers from
plugins. For each object it picks a viewer in this order:

1. a viewer registered for the exact type;
2. a viewer registered for a prefix ending in `/*`;
3. a viewer registered for all types, such as the Debug Viewer.

The chosen viewer is saved per object or per tab. If the saved viewer no longer
exists, Spacewave uses the first visible viewer and records the missing
component ID.

## Wizards

Spacewave lists available wizards through `space.watchWizards`. Each needs a
type ID and a display name. The rest depends on how much setup the user
needs to do.

If you already have everything you need, supply a direct create operation
with a known builder. The wizard can create and open the object immediately.

For a setup with several steps, supply a wizard type that saves progress.
The wizard opens a temporary `wizard/*` object to collect settings. Once it
creates the requested object, it deletes the temporary one and opens the new
one.

## Objects and links between them

World operations create objects and the links between them. Object browsers
use each type's display settings and these links to decide labels and
visibility. A viewer should read object state through typed resources and
watch RPCs. It should not walk the World itself in React.
