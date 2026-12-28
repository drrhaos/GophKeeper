package tuiclient

import (
	"path/filepath"

	"gophkeeper/internal/client/keeper"
)

const (
	fieldName = iota
	fieldLogin
	fieldPassword
	fieldData
	fieldNumber
	fieldCVC
	fieldDate
	fieldOwner
	fieldFile // строка файла: не поле ввода
	fieldCount
)

// recordFields возвращает текстовые поля записи в порядке полей формы.
func recordFields(r *keeper.Record) [fieldFile]*string {
	return [fieldFile]*string{
		&r.Name, &r.Login, &r.Password, &r.Data, &r.CardNumber, &r.CardCVC, &r.CardDate, &r.CardOwner,
	}
}

// sameContent сравнивает только данные, которые вводит пользователь.
func sameContent(a, b keeper.Record) bool {
	a.Pending, b.Pending = false, false
	a.Revision, b.Revision = "", ""
	return a == b
}

// remoteChanged сообщает, что в хранилище другая версия записи. Если данные те же,
// а версия другая, у записи заменили файл на новый с тем же именем.
func remoteChanged(rec, base keeper.Record) bool {
	return !sameContent(rec, base) || (rec.Revision != base.Revision && rec.FileName != "")
}

// form правая панель: запись и ее несохраненные изменения.
type form struct {
	fields [fieldFile]*field
	focus  int
	reveal bool

	active bool          // показана запись или черновик
	draft  bool          // записи еще нет в хранилище
	force  bool          // черновик нужно сохранить, даже если поля не менялись
	stale  bool          // запись изменилась, пока ее редактировали
	base   keeper.Record // запись без несохраненных изменений
	gen    int           // растет при показе другой записи

	fileName string // имя файла после сохранения
	newFile  string // путь к файлу, который будет прикреплен
}

func newForm() *form {
	return &form{fields: [fieldFile]*field{
		newField("Имя", false),
		newField("Логин", false),
		newField("Пароль", true),
		newAreaField("Описание"),
		newField("Номер карты", false),
		newField("CVC", true),
		newField("Срок действия", false),
		newField("Владелец", false),
	}}
}

// load показывает запись и отбрасывает несохраненные изменения.
func (f *form) load(rec keeper.Record) {
	if f.active && !f.draft && f.base.ID == rec.ID {
		// Та же запись: обновляем только отличия, чтобы не сбить курсор.
		values := recordFields(&rec)
		for i, fl := range f.fields {
			if fl.value() != *values[i] {
				fl.set(*values[i])
			}
		}
	} else {
		f.gen++
		values := recordFields(&rec)
		for i, fl := range f.fields {
			fl.set(*values[i])
		}
		f.setReveal(false)
	}
	f.active, f.draft, f.force, f.stale = true, false, false, false
	f.base, f.fileName, f.newFile = rec, rec.FileName, ""
}

// startDraft открывает новую запись.
func (f *form) startDraft(name string) {
	f.active = false
	f.load(keeper.Record{Name: name})
	f.draft = true
}

func (f *form) clear() {
	f.active = false
	f.load(keeper.Record{})
	f.active = false
}

// record собирает запись из полей.
func (f *form) record() keeper.Record {
	rec := f.base
	values := recordFields(&rec)
	for i, fl := range f.fields {
		*values[i] = fl.value()
	}
	rec.FileName = f.fileName
	return rec
}

func (f *form) dirty() bool {
	return f.active && (f.force || f.newFile != "" || !sameContent(f.record(), f.base))
}

func (f *form) attach(path string) {
	f.newFile, f.fileName = path, filepath.Base(path)
}

func (f *form) detach() {
	f.newFile, f.fileName = "", ""
}

func (f *form) setReveal(on bool) {
	f.reveal = on
	for _, fl := range f.fields {
		if !fl.multi {
			fl.setReveal(on)
		}
	}
}

// merge принимает новую версию записи. Поля, которые отличаются от образца
// ours, пользователь изменил, они остаются как есть.
func (f *form) merge(ours keeper.Record, oursFile string, rec keeper.Record) {
	current := f.record()
	was, is, fresh := recordFields(&ours), recordFields(&current), recordFields(&rec)
	for i, fl := range f.fields {
		if *was[i] == *is[i] && *is[i] != *fresh[i] {
			fl.set(*fresh[i])
		}
	}
	if f.newFile == oursFile && current.FileName == ours.FileName {
		f.fileName, f.newFile = rec.FileName, ""
	}
	f.base = rec
}

// saved принимает результат сохранения. Текст, набранный во время сохранения, остается.
func (f *form) saved(sent keeper.Record, sentFile string, rec keeper.Record) {
	f.draft, f.force, f.stale = false, false, false
	f.merge(sent, sentFile, rec)
}

// orphan превращает правки удаленной записи в новую запись. Возвращает true,
// если вместе с записью пропал ее файл.
func (f *form) orphan() bool {
	lost := f.newFile == "" && f.fileName != ""
	if lost {
		f.fileName = ""
	}
	f.base = keeper.Record{}
	f.draft, f.force, f.stale = true, true, false
	return lost
}

func (f *form) blur() {
	for _, fl := range f.fields {
		fl.blur()
	}
}

// setFocus переводит ввод в поле i.
func (f *form) setFocus(i int) {
	f.blur()
	f.focus = (i + fieldCount) % fieldCount
	if f.focus < fieldFile {
		f.fields[f.focus].focus()
	}
}

// input возвращает поле, в котором стоит курсор, или nil на строке файла.
func (f *form) input() *field {
	if f.focus < fieldFile {
		return f.fields[f.focus]
	}
	return nil
}
