package provider

// Descriptions shared by anyscale_scheduler_config and its data source. Each
// attribute carries identical behavior, so one constant keeps them from drifting.

const schedulerBorrowPreemptionDescription = "Whether this queue may preempt workloads in other queues of its cohort in order to borrow quota beyond its own: `never` or `lower_priority`."
const schedulerCreatedAtDescription = "When this config version was applied, RFC 3339."
const schedulerCreatorIDDescription = "ID of the user that applied this config version. May be `null` for versions applied by an automated process that the API does not attribute to a user."
const schedulerDefaultPriorityDescription = "Priority assigned to a matching workload that requests none."
const schedulerFlavorNameDescription = "Name of the flavor, referenced by `resource_queues[].resource_groups[].flavors[].name`."
const schedulerFlavorQuotaDescription = "Quota for each covered resource type on this flavor."
const schedulerFlavorSelectorDescription = "Node label expressions selecting the machines this flavor covers. All expressions must match (AND)."
const schedulerMaxIdleDurationDescription = "How long a machine may sit idle before being reclaimed, as a duration string (for example `10m`)."
const schedulerMaxPriorityDescription = "Highest priority a matching workload may request."
const schedulerMaxWorkloadsDescription = "How many workloads a machine may run before being rotated out."
const schedulerMinPriorityDescription = "Lowest priority a matching workload may request."
const schedulerQueueFlavorNameDescription = "Name of a flavor declared in `resource_flavors`."
const schedulerQueueNameDescription = "Name of the queue, referenced by `scheduling_rules[].resource_queue`."
const schedulerQueueQuotaDescription = "Quota for this queue, grouped by the resource types each group governs."
const schedulerReclaimPreemptionDescription = "Whether this queue may preempt workloads in other queues of its cohort to reclaim quota it lent out: `never`, `lower_priority`, or `any`."
const schedulerRotationIntervalDescription = "How long a machine may serve before being rotated out, as a duration string (for example `24h`)."
const schedulerWithinQueuePreemptionDescription = "Whether a workload in this queue may preempt another workload in the same queue: `never` or `lower_priority`."
