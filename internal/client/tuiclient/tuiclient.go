// Package tuiclient реализует TUI инфтерфейс.
package tuiclient

import (
	"context"
	"fmt"
	"image"
	"os"
	"path/filepath"

	"gophkeeper/internal/client/configure"
	"gophkeeper/internal/client/grpcclient"
	"gophkeeper/pkg/proto"

	"github.com/marcusolsson/tui-go"
)

// Form описывает структуру графического интерфейса.
type Form struct {
	ui       tui.UI
	listRows *tui.List
	treeRows []treeRow // строки дерева в том же порядке, что и в listRows
	cfg      configure.Config

	statusField    *tui.Label
	nameEdit       *tui.TextEdit
	loginEdit      *tui.TextEdit
	passwordEdit   *tui.TextEdit
	dataEdit       *tui.TextEdit
	cardNumberEdit *tui.TextEdit
	cardCVCEdit    *tui.TextEdit
	cardDateEdit   *tui.TextEdit
	cardOwnerEdit  *tui.TextEdit

	addButton    *tui.Button
	saveButton   *tui.Button
	deleteButton *tui.Button
	cancelButton *tui.Button

	boxFile        *tui.Box
	fileNameLabel  *tui.Label
	fileNameEdit   *tui.TextEdit
	addFileButton  *tui.Button
	delFileButton  *tui.Button
	loadFileButton *tui.Button

	saveFileButton     *tui.Button
	cancelFileButton   *tui.Button
	saveLoadFileButton *tui.Button

	statusBar *tui.StatusBar

	cli        *grpcclient.GRPCClient
	listFields *proto.ListFielsdKeepResponse

	chainFocus tui.SimpleFocusChain

	change      bool
	fileMode    bool   // открыт ввод пути к файлу
	fileName    string // имя файла текущей записи
	pendingFile string // путь к файлу, который нужно загрузить при сохранении
}

// NewForm создает базовую форму.
func (fm *Form) NewForm(cfg configure.Config, buildVersion string, buildDate string) {
	fm.cfg = cfg
	var err error
	formLogin := FormLogin{}
	formLogin.NewFormLogin(cfg, buildVersion, buildDate)
	if formLogin.Cli == nil {
		return
	}
	fm.cli = formLogin.Cli

	boxGeneral := fm.build()

	fm.ui, err = tui.New(boxGeneral)
	if err != nil {
		panic(err)
	}

	fm.ui.SetKeybinding("Esc", func() { fm.ui.Quit() })
	fm.ui.SetKeybinding("Up", fm.upList)
	fm.ui.SetKeybinding("Down", fm.downList)

	if err := fm.loadItems(); err != nil {
		fm.statusBar.SetText(err.Error())
	}

	fm.selectFirst()
	fm.setChainFocus(0)
	if err := fm.ui.Run(); err != nil {
		panic(err)
	}
}

// build создает виджеты формы и назначает обработчики.
func (fm *Form) build() *tui.Box {
	fm.listRows = tui.NewList()

	fm.statusField = tui.NewLabel("")

	gridFields := tui.NewGrid(2, 8)
	gridFields.SetBorder(true)

	gridFields.SetCell(image.Point{0, 0}, tui.NewLabel("Имя"))
	fm.nameEdit = tui.NewTextEdit()
	gridFields.SetCell(image.Point{1, 0}, fm.nameEdit)

	gridFields.SetCell(image.Point{0, 1}, tui.NewLabel("Логин"))
	fm.loginEdit = tui.NewTextEdit()
	gridFields.SetCell(image.Point{1, 1}, fm.loginEdit)

	gridFields.SetCell(image.Point{0, 2}, tui.NewLabel("Пароль"))
	fm.passwordEdit = tui.NewTextEdit()
	gridFields.SetCell(image.Point{1, 2}, fm.passwordEdit)

	gridFields.SetCell(image.Point{0, 3}, tui.NewLabel("Описание"))
	fm.dataEdit = tui.NewTextEdit()
	gridFields.SetCell(image.Point{1, 3}, fm.dataEdit)

	gridFields.SetCell(image.Point{0, 4}, tui.NewLabel("Номер карты"))
	fm.cardNumberEdit = tui.NewTextEdit()
	gridFields.SetCell(image.Point{1, 4}, fm.cardNumberEdit)

	gridFields.SetCell(image.Point{0, 5}, tui.NewLabel("CVC карты"))
	fm.cardCVCEdit = tui.NewTextEdit()
	gridFields.SetCell(image.Point{1, 5}, fm.cardCVCEdit)

	gridFields.SetCell(image.Point{0, 6}, tui.NewLabel("Дата окончания срока действия карты"))
	fm.cardDateEdit = tui.NewTextEdit()
	gridFields.SetCell(image.Point{1, 6}, fm.cardDateEdit)

	gridFields.SetCell(image.Point{0, 7}, tui.NewLabel("Владелец карты"))
	fm.cardOwnerEdit = tui.NewTextEdit()
	gridFields.SetCell(image.Point{1, 7}, fm.cardOwnerEdit)

	sidebarList := tui.NewVBox(fm.listRows)
	sidebarList.SetBorder(true)

	boxButton := tui.NewHBox()
	boxButton.SetBorder(true)
	fm.addButton = tui.NewButton("  Добавить  ")
	boxButton.Append(fm.addButton)
	boxButton.SetBorder(true)
	fm.saveButton = tui.NewButton("  Сохранить  ")
	boxButton.Append(fm.saveButton)
	fm.deleteButton = tui.NewButton("  Удалить  ")
	boxButton.Append(fm.deleteButton)
	boxButton.Append(tui.NewSpacer())
	fm.cancelButton = tui.NewButton("  Отменить  ")
	boxButton.Append(fm.cancelButton)

	fm.boxFile = tui.NewHBox()
	fm.fileNameLabel = tui.NewLabel("Файл: ")
	fm.boxFile.Append(fm.fileNameLabel)
	fm.fileNameEdit = tui.NewTextEdit()
	fm.fileNameEdit.SetSizePolicy(tui.Expanding, tui.Minimum)
	fm.boxFile.Append(fm.fileNameEdit)
	fm.addFileButton = tui.NewButton("  Добавить  ")
	fm.boxFile.Append(fm.addFileButton)
	fm.saveFileButton = tui.NewButton("  Сохранить  ")
	fm.cancelFileButton = tui.NewButton("  Отменить  ")

	fm.saveLoadFileButton = tui.NewButton("  Сохранить  ")
	fm.delFileButton = tui.NewButton("  Удалить  ")
	fm.boxFile.Append(fm.delFileButton)
	fm.loadFileButton = tui.NewButton("  Скачать  ")
	fm.boxFile.Append(fm.loadFileButton)

	fieldSidebar := tui.NewVBox(gridFields, fm.boxFile, tui.NewSpacer())
	fieldSidebar.SetBorder(true)
	fieldSidebar.SetSizePolicy(tui.Expanding, tui.Expanding)

	fm.statusBar = tui.NewStatusBar("Соединен с сервером")

	fieldBox := tui.NewVBox(fm.statusField,
		fieldSidebar,
		boxButton,
	)
	fieldBox.SetBorder(true)
	boxGeneral := tui.NewVBox(
		tui.NewHBox(
			sidebarList,
			fieldBox,
		),
		fm.statusBar,
	)

	fm.listRows.OnSelectionChanged(fm.setFeld)

	fm.saveButton.OnActivated(fm.saveField)
	fm.addButton.OnActivated(fm.addField)
	fm.deleteButton.OnActivated(fm.deleteField)
	fm.cancelButton.OnActivated(fm.cancelField)

	fm.addFileButton.OnActivated(fm.addFile)
	fm.saveFileButton.OnActivated(fm.saveFile)
	fm.loadFileButton.OnActivated(fm.loadFile)
	fm.saveLoadFileButton.OnActivated(fm.saveLoadFile)
	fm.cancelFileButton.OnActivated(fm.cancelFile)
	fm.delFileButton.OnActivated(fm.deleteFile)

	fm.nameEdit.OnTextChanged(fm.setChanged)
	fm.loginEdit.OnTextChanged(fm.setChanged)
	fm.passwordEdit.OnTextChanged(fm.setChanged)
	fm.dataEdit.OnTextChanged(fm.setChanged)
	fm.cardNumberEdit.OnTextChanged(fm.setChanged)
	fm.cardCVCEdit.OnTextChanged(fm.setChanged)
	fm.cardDateEdit.OnTextChanged(fm.setChanged)
	fm.cardOwnerEdit.OnTextChanged(fm.setChanged)

	return boxGeneral
}

// loadItems обновляет список записей. Записи, которые удалось прочитать,
// показываются, даже если функция вернула ошибку.
func (fm *Form) loadItems() error {
	var err error
	fm.listFields, err = fm.cli.GetListFields()
	fm.renderTree()
	return err
}

// renderTree перестраивает дерево имен и сбрасывает выбор.
func (fm *Form) renderTree() {
	fm.treeRows = buildTree(fm.listFields.GetData())
	fm.listRows.RemoveItems()
	for _, row := range fm.treeRows {
		fm.listRows.AddItems(row.label)
	}
}

// selectRecord выбирает запись в дереве.
func (fm *Form) selectRecord(uuid string) {
	for i, row := range fm.treeRows {
		if row.uuid == uuid {
			fm.listRows.Select(i)
			return
		}
	}
}

// selectFirst выбирает первую запись, пропуская папки.
func (fm *Form) selectFirst() {
	fm.listRows.SetSelected(-1)
	fm.moveSelection(1)
}

// moveSelection переходит к соседней записи по кругу, пропуская папки.
func (fm *Form) moveSelection(step int) {
	total := len(fm.treeRows)
	i := fm.listRows.Selected()
	if i < 0 && step < 0 {
		i = 0
	}
	for range fm.treeRows {
		i = (i + step + total) % total
		if fm.treeRows[i].uuid != "" {
			fm.listRows.Select(i)
			return
		}
	}
}

// currentUUID возвращает UUID выбранной записи или пустую строку.
func (fm *Form) currentUUID() string {
	if i := fm.listRows.Selected(); i >= 0 && i < len(fm.treeRows) {
		return fm.treeRows[i].uuid
	}
	return ""
}

// selected возвращает UUID выбранной записи.
func (fm *Form) selected() (string, bool) {
	uuid := fm.currentUUID()
	if uuid == "" {
		fm.statusBar.SetText("Запись не выбрана")
		return "", false
	}
	return uuid, true
}

func (fm *Form) resetChanges() {
	fm.change = false
	fm.pendingFile = ""
	fm.statusField.SetText("")
}

func (fm *Form) saveField(_ *tui.Button) {
	uuid, ok := fm.selected()
	if !ok {
		return
	}

	res, err := fm.cli.SaveField(&proto.EditFieldKeepRequest{
		Uuid: uuid,
		Data: &proto.FieldKeep{
			Name:       fm.nameEdit.Text(),
			Login:      fm.loginEdit.Text(),
			Password:   fm.passwordEdit.Text(),
			Data:       fm.dataEdit.Text(),
			CardNumber: fm.cardNumberEdit.Text(),
			CardCVC:    fm.cardCVCEdit.Text(),
			CardDate:   fm.cardDateEdit.Text(),
			CardOwner:  fm.cardOwnerEdit.Text(),
			FileName:   fm.fileName,
		},
	})
	if err != nil {
		fm.statusBar.SetText(err.Error())
		return
	}

	if fm.pendingFile != "" {
		err = fm.cli.Upload(context.Background(), uuid, fm.pendingFile)
		if err != nil {
			fm.statusBar.SetText(fmt.Sprintf("Запись сохранена, но файл не загружен: %s", err))
			return
		}
	}

	fm.listFields.Data[uuid] = res.Data

	fm.resetChanges()
	fm.renderTree()
	fm.selectRecord(uuid)
	fm.setChainFocus(0)
	fm.statusBar.SetText("Запись успешно сохранена")
}

func (fm *Form) addField(_ *tui.Button) {
	if fm.change {
		fm.statusBar.SetText("Сохраните изменения")
		return
	}

	res, err := fm.cli.AddField(&proto.AddFieldKeepRequest{Data: &proto.FieldKeep{}})
	if err != nil {
		fm.statusBar.SetText(err.Error())
		return
	}

	err = fm.loadItems()
	fm.selectRecord(res.GetUuid())
	if err != nil {
		fm.statusBar.SetText(err.Error())
		return
	}
	fm.statusBar.SetText("Запись успешно добавлена")
}

func (fm *Form) deleteField(_ *tui.Button) {
	if fm.change {
		fm.statusBar.SetText("Сохраните изменения")
		return
	}
	uuid, ok := fm.selected()
	if !ok {
		return
	}

	_, err := fm.cli.DelField(&proto.DeleteFieldKeepRequest{Uuid: uuid})
	if err != nil {
		fm.statusBar.SetText(err.Error())
		return
	}
	err = fm.loadItems()
	fm.selectFirst()
	if err != nil {
		fm.statusBar.SetText(err.Error())
		return
	}
	fm.statusBar.SetText("Запись успешно удалена")
}

func (fm *Form) cancelField(_ *tui.Button) {
	if !fm.change {
		return
	}
	if _, ok := fm.selected(); !ok {
		return
	}

	fm.resetChanges()
	fm.setFeld(fm.listRows)
	fm.setChainFocus(0)
	fm.statusBar.SetText("Изменения отменены")
}

func (fm *Form) setFeld(_ *tui.List) {
	if fm.change {
		return
	}

	field := fm.listFields.GetData()[fm.currentUUID()]
	fm.nameEdit.SetText(field.GetName())
	fm.loginEdit.SetText(field.GetLogin())
	fm.passwordEdit.SetText(field.GetPassword())
	fm.dataEdit.SetText(field.GetData())
	fm.cardNumberEdit.SetText(field.GetCardNumber())
	fm.cardCVCEdit.SetText(field.GetCardCVC())
	fm.cardDateEdit.SetText(field.GetCardDate())
	fm.cardOwnerEdit.SetText(field.GetCardOwner())
	fm.fileName = field.GetFileName()
	fm.fileNameEdit.SetText(fm.fileName)
}

// setFileButtons заменяет кнопки после подписи и поля с именем файла.
func (fm *Form) setFileButtons(buttons ...*tui.Button) {
	for fm.boxFile.Length() > 2 {
		fm.boxFile.Remove(fm.boxFile.Length() - 1)
	}
	for _, button := range buttons {
		fm.boxFile.Append(button)
	}
}

// openFileInput показывает поле ввода пути к файлу.
func (fm *Form) openFileInput(label string, chain int, confirm *tui.Button) {
	fm.fileMode = true
	fm.setFileButtons(confirm, fm.cancelFileButton)
	fm.fileNameLabel.SetText(label)
	fm.fileNameEdit.SetText("")
	fm.setChainFocus(chain)
}

// closeFileInput возвращает обычный вид строки с файлом.
func (fm *Form) closeFileInput() {
	fm.fileMode = false
	fm.setFileButtons(fm.addFileButton, fm.delFileButton, fm.loadFileButton)
	fm.fileNameLabel.SetText("Файл: ")
	fm.fileNameEdit.SetText(fm.fileName)
	if fm.change {
		fm.setChainFocus(4)
	} else {
		fm.setChainFocus(0)
	}
}

func (fm *Form) addFile(_ *tui.Button) {
	if _, ok := fm.selected(); !ok {
		return
	}
	fm.openFileInput("Укажите путь до файла: ", 1, fm.saveFileButton)
}

func (fm *Form) saveFile(_ *tui.Button) {
	path := fm.fileNameEdit.Text()
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		fm.statusBar.SetText("Файл не существует")
		return
	}

	fm.pendingFile = path
	fm.fileName = filepath.Base(path)
	fm.setChanged(nil)
	fm.closeFileInput()
	fm.statusBar.SetText("Файл добавлен. Сохраните запись, чтобы загрузить его")
}

func (fm *Form) deleteFile(_ *tui.Button) {
	if _, ok := fm.selected(); !ok {
		return
	}
	if fm.fileName == "" {
		fm.statusBar.SetText("У записи нет файла")
		return
	}
	fm.pendingFile = ""
	fm.fileName = ""
	fm.setChanged(nil)
	fm.closeFileInput()
	fm.statusBar.SetText("Файл будет удален после сохранения записи")
}

func (fm *Form) cancelFile(_ *tui.Button) {
	fm.closeFileInput()
}

func (fm *Form) loadFile(_ *tui.Button) {
	uuid, ok := fm.selected()
	if !ok {
		return
	}
	if fm.listFields.GetData()[uuid].GetFileName() == "" {
		fm.statusBar.SetText("У записи нет сохраненного файла")
		return
	}
	fm.openFileInput("Укажите путь для сохранения файла: ", 2, fm.saveLoadFileButton)
}

func (fm *Form) saveLoadFile(_ *tui.Button) {
	uuid, ok := fm.selected()
	if !ok {
		return
	}
	destPath := fm.fileNameEdit.Text()
	if destPath == "" {
		fm.statusBar.SetText("Не указан путь")
		return
	}
	if err := fm.cli.Download(context.Background(), uuid, destPath); err != nil {
		fm.statusBar.SetText(fmt.Sprintf("Не удалось скачать файл: %s", err))
		return
	}

	fm.closeFileInput()
	fm.statusBar.SetText("Файл сохранен")
}

func (fm *Form) setChainFocus(name int) {
	switch name {
	case 0:
		fm.chainFocus.Set(
			fm.nameEdit,
			fm.loginEdit,
			fm.passwordEdit,
			fm.dataEdit,
			fm.cardNumberEdit,
			fm.cardCVCEdit,
			fm.cardDateEdit,
			fm.cardOwnerEdit,
			fm.addFileButton,
			fm.delFileButton,
			fm.loadFileButton,
			fm.addButton,
			fm.saveButton,
			fm.deleteButton,
			fm.cancelButton,
		)
	case 1:
		fm.chainFocus.Set(
			fm.fileNameEdit,
			fm.saveFileButton,
			fm.cancelFileButton,
		)
	case 2:
		fm.chainFocus.Set(
			fm.fileNameEdit,
			fm.saveLoadFileButton,
			fm.cancelFileButton,
		)
	case 4:
		fm.chainFocus.Set(
			fm.nameEdit,
			fm.loginEdit,
			fm.passwordEdit,
			fm.dataEdit,
			fm.cardNumberEdit,
			fm.cardCVCEdit,
			fm.cardDateEdit,
			fm.cardOwnerEdit,
			fm.addFileButton,
			fm.delFileButton,
			fm.loadFileButton,
			fm.saveButton,
			fm.cancelButton,
		)
	}
	fm.ui.SetFocusChain(&fm.chainFocus)
}

func (fm *Form) setChanged(_ *tui.TextEdit) {
	if !fm.change {
		fm.change = true
		fm.statusField.SetText("* Запись изменена. Сохраните запись или отмените изменения.")
	}
}

func (fm *Form) upList() {
	if fm.change || fm.fileMode {
		return
	}
	fm.moveSelection(-1)
}

func (fm *Form) downList() {
	if fm.change || fm.fileMode {
		return
	}
	fm.moveSelection(1)
}
