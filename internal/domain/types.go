package domain

type Gender string

const (
	GenderMale       Gender = "male"
	GenderFemale     Gender = "female"
	GenderUnverified Gender = "unverified"
)

type Role string

const (
	RoleUser         Role = "user"
	RoleCoach        Role = "coach"
	RoleNutritionist Role = "nutritionist"
	RoleAdmin        Role = "admin"
)

type FitnessLevel string

const (
	FitnessLevelBeginner     FitnessLevel = "beginner"
	FitnessLevelIntermediate FitnessLevel = "intermediate"
	FitnessLevelAdvanced     FitnessLevel = "advanced"
)

type SwipeAction string

const (
	SwipeActionLike      SwipeAction = "like"
	SwipeActionPass      SwipeAction = "pass"
	SwipeActionSuperlike SwipeAction = "superlike"
)

type MessageKind string

const (
	MessageKindText  MessageKind = "text"
	MessageKindImage MessageKind = "image"
	MessageKindGif   MessageKind = "gif"
)

type EventKind string

const (
	EventKindEvent          EventKind = "event"
	EventKindPartnerRequest EventKind = "partner_request"
)

type EventStatus string

const (
	EventStatusOpen      EventStatus = "open"
	EventStatusClosed    EventStatus = "closed"
	EventStatusCancelled EventStatus = "cancelled"
)

type ParticipantStatus string

const (
	ParticipantRequested ParticipantStatus = "requested"
	ParticipantAccepted  ParticipantStatus = "accepted"
	ParticipantDeclined  ParticipantStatus = "declined"
	ParticipantCancelled ParticipantStatus = "cancelled"
)

type UpgradeStatus string

const (
	UpgradePending  UpgradeStatus = "pending"
	UpgradeApproved UpgradeStatus = "approved"
	UpgradeRejected UpgradeStatus = "rejected"
)

type RequestedRole string

const (
	RequestedRoleCoach        RequestedRole = "coach"
	RequestedRoleNutritionist RequestedRole = "nutritionist"
)

type BookingKind string

const (
	BookingCoachOnline  BookingKind = "coach_session_online"
	BookingCoachOffline BookingKind = "coach_session_offline"
	BookingDietPlan     BookingKind = "diet_plan"
)

type BookingStatus string

const (
	BookingPending   BookingStatus = "pending"
	BookingConfirmed BookingStatus = "confirmed"
	BookingCompleted BookingStatus = "completed"
	BookingCancelled BookingStatus = "cancelled"
	BookingRefunded  BookingStatus = "refunded"
)

type SubscriptionTier string

const (
	TierFree SubscriptionTier = "free"
	TierPlus SubscriptionTier = "plus"
	TierGold SubscriptionTier = "gold"
)

type SubscriptionStatus string

const (
	SubActive    SubscriptionStatus = "active"
	SubCancelled SubscriptionStatus = "cancelled"
	SubExpired   SubscriptionStatus = "expired"
)

type WorkoutSlot string

const (
	SlotMorning   WorkoutSlot = "morning"
	SlotAfternoon WorkoutSlot = "afternoon"
	SlotEvening   WorkoutSlot = "evening"
	SlotNight     WorkoutSlot = "night"
)

type NotificationKind string

const (
	NotifMatch            NotificationKind = "match"
	NotifMessage          NotificationKind = "message"
	NotifEventJoin        NotificationKind = "event_join"
	NotifMeetupVerified   NotificationKind = "meetup_verified"
	NotifUpgradeApproved  NotificationKind = "upgrade_approved"
	NotifBoostExpiring    NotificationKind = "boost_expiring"
	NotifBookingNew       NotificationKind = "booking_new"
	NotifBookingConfirmed NotificationKind = "booking_confirmed"
)
