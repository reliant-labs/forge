"""A field inside a list every object ships is refused."""
# expect: field 'spec.template.spec.containers.image' lies inside list 'spec.template.spec.containers'
import forge

_x = forge.InventoryObject {group = "batch", resource = "jobs", fields = ["spec.template.spec.containers.image"], lists = [forge.InventoryList {path = "status.nested", lists = [forge.InventoryList {path = "items", fields = ["name"], max = 1}]}]}
