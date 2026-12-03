package history

type AccountChangedError struct{ Err error }

func (e *AccountChangedError) Error() string { return e.Err.Error() }

func (e *AccountChangedError) Unwrap() error { return e.Err }
