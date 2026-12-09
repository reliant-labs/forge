"""A field inside a list the object declares is refused, naming how to declare it."""
# expect: field 'status.flavorsUsage.resources' lies inside list 'status.flavorsUsage'
import forge

_x = forge.InventoryObject {resource = "clusterqueues", fields = ["status.flavorsUsage.resources"], lists = [forge.InventoryList {path = "status.flavorsUsage", fields = ["name"], lists = [forge.InventoryList {path = "items", fields = ["name"], max = 1}]}]}
