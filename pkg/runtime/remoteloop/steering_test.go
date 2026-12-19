package remoteloop

import (
	"context"
	"errors"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep/modelsteptest"
)

// queuedInbox hands out what it holds once.
type queuedInbox struct{ messages []models.AgentRunIntervention }

func (i *queuedInbox) Read(string) []models.AgentRunIntervention {
	out := i.messages
	i.messages = nil
	return out
}

func followUp(id, text string) models.AgentRunIntervention {
	return models.AgentRunIntervention{ID: id, Instruction: text, Actor: models.ActivityActor{Type: "user", ID: "u1"},
		ConversationMessage: &models.ConversationMessageDelivery{ConversationID: "c1", MessageID: "msg-" + id, Sequence: 5,
			Sender: models.ConversationParticipant{Type: models.ConversationParticipantUser, ID: "u1"}}}
}

func TestDriverReadsANewMessageBeforeItsNextModelCall(t *testing.T) {
	inbox := &queuedInbox{}
	n := 0
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		n++
		if n == 1 {
			// The person says more while the first step runs.
			inbox.messages = []models.AgentRunIntervention{followUp("i1", "and make it bigger")}
			return modelsteptest.StepResult(req, "", keyCall("call-1"))
		}
		return modelsteptest.StepResult(req, "")
	}}
	recorder := &memoryRecorder{}
	end, err := (&Driver{Host: host, Calls: &countingCalls{}, Journal: &memoryJournal{}, Recorder: recorder, Inbox: inbox}).Run(context.Background(), testFrame())
	if err != nil || end != EndFinished {
		t.Fatalf("end %q, err %v", end, err)
	}
	if len(recorder.steps) != 2 || len(recorder.steps[0].Steering) != 0 || len(recorder.steps[1].Steering) != 1 {
		t.Fatalf("steps %+v; want the message on the second step", recorder.steps)
	}
	if got := len(host.Requests[1].Entries); got != 4 {
		t.Fatalf("second request renders %d entries, want the message, the call, its result and the new message", got)
	}
}

func TestKeeperKeepsAStepsMessagesFromTheRunsOwnCopy(t *testing.T) {
	store := newKeeperStore()
	store.run.PendingInterventions = []models.AgentRunIntervention{followUp("i0", "open it"), followUp("i1", "and make it bigger")}
	store.run.ConsumedInterventions = 1
	step := Step{Index: 0, Assistant: modelsteptest.StepResult(models.ModelStepRequest{}, "").Assistant,
		Steering: []models.AgentRunIntervention{{ID: "i1", Instruction: "something else"}}}
	if _, err := (&Keeper{Store: store}).Keep(context.Background(), testFrame(), []Step{step}); err != nil {
		t.Fatal(err)
	}
	write := store.wrote[0].Steps[0]
	if write.SteeringFrom != 1 || write.SteeringThrough != 2 || len(write.Steering) != 1 {
		t.Fatalf("steering %d..%d %+v", write.SteeringFrom, write.SteeringThrough, write.Steering)
	}
	if text := write.Steering[0].User.Content[0].Text; text != "and make it bigger" {
		t.Fatalf("kept %q; want the run's own words", text)
	}
}

func TestKeeperRefusesMessagesTheRunDoesNotHave(t *testing.T) {
	store := newKeeperStore()
	step := Step{Index: 0, Assistant: modelsteptest.StepResult(models.ModelStepRequest{}, "").Assistant,
		Steering: []models.AgentRunIntervention{followUp("nope", "x")}}
	_, err := (&Keeper{Store: store}).Keep(context.Background(), testFrame(), []Step{step})
	var refused *RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("err %v; want refused", err)
	}
}

func TestDriverMakesAnEmptyStepAgainWhenThePersonSaysMore(t *testing.T) {
	inbox := &queuedInbox{}
	n := 0
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		n++
		switch n {
		case 1:
			// Made on "can you open", before the rest of the words.
			return modelsteptest.StepResult(req, "")
		case 2:
			return modelsteptest.StepResult(req, "", keyCall("call-1"))
		}
		return modelsteptest.StepResult(req, "")
	}}
	listened := 0
	listening := func(context.Context, *Frame) (bool, error) {
		listened++
		if listened == 1 {
			inbox.messages = []models.AgentRunIntervention{followUp("i1", "Spotify")}
			return true, nil
		}
		return false, nil
	}
	recorder := &memoryRecorder{}
	journal := &memoryJournal{}
	end, err := (&Driver{Host: host, Calls: &countingCalls{}, Journal: journal, Recorder: recorder, Inbox: inbox, Listening: listening}).Run(context.Background(), testFrame())
	if err != nil || end != EndFinished {
		t.Fatalf("end %q, err %v", end, err)
	}
	if len(recorder.steps) != 2 || recorder.steps[0].Final() || len(recorder.steps[0].Steering) != 1 || recorder.steps[0].Index != 0 {
		t.Fatalf("steps %+v; want the step made again with the new words, then the final one", recorder.steps)
	}
	if listened != 2 || n != 3 {
		t.Fatalf("listened %d, model calls %d; want the dropped step, the step again and the final", listened, n)
	}
}

func TestDriverMakesAnEmptyStepAgainWithTheWordsItHadAlreadyRead(t *testing.T) {
	inbox := &queuedInbox{messages: []models.AgentRunIntervention{followUp("i1", "um let's search")}}
	n := 0
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		n++
		return modelsteptest.StepResult(req, "")
	}}
	listened := 0
	listening := func(context.Context, *Frame) (bool, error) {
		listened++
		if listened == 1 {
			inbox.messages = []models.AgentRunIntervention{followUp("i2", "for Hindi songs")}
			return true, nil
		}
		return false, nil
	}
	recorder := &memoryRecorder{}
	end, err := (&Driver{Host: host, Calls: &countingCalls{}, Journal: &memoryJournal{}, Recorder: recorder, Inbox: inbox, Listening: listening}).Run(context.Background(), testFrame())
	if err != nil || end != EndFinished {
		t.Fatalf("end %q, err %v", end, err)
	}
	if len(recorder.steps) != 1 || len(recorder.steps[0].Steering) != 2 || recorder.steps[0].Steering[0].ID != "i1" || recorder.steps[0].Steering[1].ID != "i2" {
		t.Fatalf("steps %+v; want one final step carrying both messages in order", recorder.steps)
	}
	if got := len(host.Requests[1].Entries); got != len(host.Requests[0].Entries)+1 {
		t.Fatalf("second request renders %d entries after %d; want the earlier message once and the new one", got, len(host.Requests[0].Entries))
	}
}
