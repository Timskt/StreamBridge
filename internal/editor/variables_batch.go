package editor

import (
	"context"
	"errors"
	"slices"
	"sync"

	"streambridge/internal/automation"
)

const maxPendingVariableWrites = 16

var errVariableWriteQueueFull = errors.New("persistent variable write queue is full")

type variableWriteQueue struct {
	mu      sync.Mutex
	pending *variableWriteBatch
}

type variableWriteBatch struct {
	entries []*queuedVariableWrite
	done    chan struct{}
}

type queuedVariableWrite struct {
	ctx     context.Context
	command automation.VariableMutation
	result  variableWriteResult
}

type variableWriteResult struct {
	automation.VariableMutationResult
	overlay map[string]any
}

func (s *Server) writeVariable(ctx context.Context, store *automation.Variables, command automation.VariableMutation) variableWriteResult {
	q := s.variableWrites
	if q == nil {
		s.variableMutationMu.Lock()
		defer s.variableMutationMu.Unlock()
		return s.writeOneVariable(ctx, store, command)
	}
	if err := ctx.Err(); err != nil {
		return variableWriteFailure(err)
	}
	q.mu.Lock()
	batch := q.pending
	leader := batch == nil
	if leader {
		batch = &variableWriteBatch{done: make(chan struct{})}
		q.pending = batch
	}
	if len(batch.entries) == maxPendingVariableWrites {
		q.mu.Unlock()
		return variableWriteFailure(errVariableWriteQueueFull)
	}
	entry := &queuedVariableWrite{ctx: ctx, command: command}
	batch.entries = append(batch.entries, entry)
	q.mu.Unlock()

	// A requesting handler does the work for its peers. With no wait to fill
	// a batch, isolated writes keep the single-command path.
	if leader {
		s.variableMutationMu.Lock()
		q.mu.Lock()
		q.pending = nil
		q.mu.Unlock()
		s.commitVariableWrites(store, batch.entries)
		s.variableMutationMu.Unlock()
		close(batch.done)
		return entry.result
	}
	select {
	case <-batch.done:
		return entry.result
	case <-ctx.Done():
		q.mu.Lock()
		if q.pending == batch {
			index := slices.Index(batch.entries, entry)
			batch.entries = slices.Delete(batch.entries, index, index+1)
		}
		q.mu.Unlock()
		return variableWriteFailure(ctx.Err())
	}
}

func variableWriteFailure(err error) variableWriteResult {
	return variableWriteResult{VariableMutationResult: automation.VariableMutationResult{Err: err}}
}

func (s *Server) writeOneVariable(ctx context.Context, store *automation.Variables, command automation.VariableMutation) variableWriteResult {
	if err := ctx.Err(); err != nil {
		return variableWriteFailure(err)
	}
	if !s.availableScopes().Includes(command.Namespace) {
		return variableWriteFailure(automation.ErrVariablePermission)
	}
	return s.applyVariableConsumers(command, store.ApplyMutation(command))
}

func (s *Server) commitVariableWrites(store *automation.Variables, batch []*queuedVariableWrite) {
	entries := batch[:0]
	var commands [maxPendingVariableWrites]automation.VariableMutation
	for _, entry := range batch {
		if err := entry.ctx.Err(); err != nil {
			entry.result = variableWriteFailure(err)
			continue
		}
		if !s.availableScopes().Includes(entry.command.Namespace) {
			entry.result = variableWriteFailure(automation.ErrVariablePermission)
			continue
		}
		commands[len(entries)] = entry.command
		entries = append(entries, entry)
	}
	if len(entries) == 1 {
		entries[0].result = s.writeOneVariable(entries[0].ctx, store, commands[0])
		return
	}
	for i, result := range store.ApplyPersistentBatch(commands[:len(entries)]) {
		entries[i].result = s.applyVariableConsumers(commands[i], result)
	}
}

// Caller holds variableMutationMu, so consumers observe the accepted write
// order even when callers disconnect while the snapshot is being committed.
func (s *Server) applyVariableConsumers(command automation.VariableMutation, result automation.VariableMutationResult) variableWriteResult {
	response := variableWriteResult{VariableMutationResult: result}
	if result.Err != nil {
		return response
	}
	if command.Operation == automation.VariableChangeDelete {
		response.overlay = s.updateVariableOverlay(command.Namespace, command.Key, nil)
	} else if result.Applied {
		response.overlay = s.updateVariableOverlay(command.Namespace, command.Key, &result.Value)
	}
	return response
}
