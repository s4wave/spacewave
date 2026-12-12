---
title: ObjectTypes, Viewers, and Wizards
section: objects
order: 1
summary: Register a new kind of object, choose which viewer opens it, and let users create it from a wizard.
---

Each object in a Space lives in its World, a database of typed objects. When
you add a new kind of object, decide how people will create and open it and
how your code will read and change it.

Register a wizard to create the object and a viewer to display it. To read and change
the object, register an ObjectType that turns its key into a typed resource.
Spacewave also uses the ObjectType's label, icon and visibility settings
when it lists objects.

## Register an ObjectType

The Go registry resolves built-in ObjectTypes. To register a plugin type, call
`ObjectTypeRegistryResource.RegisterObjectType` with the plugin ID and a
unique type ID containing `/`. The registry rejects duplicate type IDs.

Keep the resource the call returns for as long as the type should be
available. Releasing the resource unregisters the type.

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

The list of wizards comes from `space.watchWizards`. A wizard can create
objects when it has a type ID and a display name, plus either a wizard type
that stores its progress or a direct create operation with a known builder.

If setup takes several steps, the wizard saves progress in a temporary
`wizard/*` object. It opens that object, collects the settings and creates the
requested object. It then deletes the temporary object and opens the new one.
A direct wizard can create and open the object immediately.

## Objects and links between them

World operations create objects and the links between them. Object browsers
use each type's display settings and these links to decide labels and
visibility. A viewer should read object state through typed resources and
watch RPCs. It should not walk the World itself in React.
