"""A list inside another declared list is refused: it nests under lists."""
# expect: list 'status.flavorsUsage.resources' lies inside list 'status.flavorsUsage'
import forge

_x = forge.InventoryObject {resource = "clusterqueues", lists = [forge.InventoryList {path = "status.flavorsUsage", fields = ["name"], lists = [forge.InventoryList {path = "items", fields = ["name"], max = 1}]}, forge.InventoryList {path = "status.flavorsUsage.resources", fields = ["name"]}]}
