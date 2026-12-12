package systemreminder

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Take is destructive and scoped to one conversation: news told twice is noise, and news about
// one conversation must not turn up in another's turn.
func TestNoticeBoxTakeIsDestructiveAndPerConversation(t *testing.T) {
	var box NoticeBox
	box.Add("conv-a", "first")
	box.Add("conv-b", "not yours")

	require.Equal(t, []string{"first"}, box.Take("conv-a"))
	assert.Empty(t, box.Take("conv-a"), "a note must be told only once")
	require.Equal(t, []string{"not yours"}, box.Take("conv-b"), "one conversation's take must not spend another's notes")
}

func TestNoticeBoxKeepsTheNewest(t *testing.T) {
	var box NoticeBox
	for _, note := range []string{"1", "2", "3", "4", "5", "6"} {
		box.Add("c", note)
	}
	assert.Equal(t, []string{"3", "4", "5", "6"}, box.Take("c"),
		"the oldest notes go first: an unread box must be bounded, and the newest news matters most")
}

func TestNoticeBoxZeroValueAndEmptyNotes(t *testing.T) {
	var box NoticeBox
	box.Add("c", "")
	assert.Empty(t, box.Take("c"))
	var nilBox *NoticeBox
	nilBox.Add("c", "ignored")
	assert.Empty(t, nilBox.Take("c"))
}

// A one-off run's prompt is a command's own template and its transcript is a sidecar file: a note
// about the conversation would be read by nobody, and — take being destructive — lost for the turn
// that follows.
func TestNoticeReminderSkipsOneOffRuns(t *testing.T) {
	var box NoticeBox
	reminder := NoticeReminder{Box: &box}
	box.Add("conv", "the user ran /commit")

	assert.Empty(t, reminder.Generate(t.Context(), Context{LogicalConversation: "conv", IsOneOff: true}))
	require.Equal(t, []string{"the user ran /commit"},
		reminder.Generate(t.Context(), Context{LogicalConversation: "conv"}))
	assert.Empty(t, reminder.Generate(t.Context(), Context{LogicalConversation: "conv"}))
}
